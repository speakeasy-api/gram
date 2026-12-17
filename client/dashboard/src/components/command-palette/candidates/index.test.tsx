import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  assistantsAvailable: true,
  scopes: [] as string[],
  grants: [] as unknown[],
  gatewayCandidateOptions: [] as Array<{ enabled: boolean }>,
  aiDetectionOptions: [] as Array<{ enabled: boolean; query: string }>,
  shadowMCPServerOptions: [] as Array<{ enabled: boolean }>,
  indexFallback: true,
  failedKinds: [] as string[],
  indexCandidates: [] as unknown[],
  indexOptions: [] as Array<{
    enabled: boolean;
    accessKey: string;
    query: string;
  }>,
  includeNewResourceFixtures: false,
  /**
   * When set, the mcp:write grant is selector-scoped to these server ids:
   * `hasScope("mcp:write")` with no resource still passes (an existential
   * check, as in useRBAC), but `hasScope("mcp:write", id)` only for listed ids.
   */
  mcpWriteResourceIds: null as string[] | null,
  inProject: true,
  /** The org slug in the path; undefined outside any organization route. */
  orgSlug: "acme" as string | undefined,
  organizations: [] as unknown[],
  activeOrganizationId: "org-acme",
  readChecks: [] as Array<{ scope: string; resourceId: string }>,
  pluginWriteAccess: false,
  /** Every RBAC check, with the resource id it was made against. */
  rbacCalls: [] as Array<{
    fn: "hasAnyScope" | "hasScope";
    scopes: string[];
    resourceId?: string;
  }>,
  mcpServers: [] as unknown[],
  gateways: [] as unknown[],
  catalogServers: [] as unknown[],
  publishStatus: undefined as unknown,
  deployment: undefined as unknown,
  rules: [] as unknown[],
  members: [] as unknown[],
  actions: [] as unknown[],
  recents: [] as unknown[],
  recentsArgs: [] as unknown[][],
  navigate: vi.fn(),
  clearQueryCache: vi.fn(),
  channelsRequest: vi.fn(),
  updateMcpServer: vi.fn(),
  /** Latest server rows by id, as the pre-update refetch returns them. */
  latestServers: {} as Record<string, unknown>,
  fetchQuery: vi.fn(),
  flags: [] as string[],
  policies: [] as unknown[],
  publishPlugins: vi.fn(),
  invalidateMcpServerQueries: vi.fn().mockResolvedValue(undefined),
  invalidateAllPublishStatus: vi.fn().mockResolvedValue(undefined),
  toastSuccess: vi.fn(),
  toastError: vi.fn(),
  // Every SDK list hook records the options it was called with so the test can
  // prove nothing fetches while the palette is closed.
  calls: {} as Record<string, unknown[]>,
  mcpSignInOptions: [] as Array<{ enabled: boolean; canReadSettings: boolean }>,
}));

vi.mock("@/hooks/useAssistantsAvailability", () => ({
  useAssistantsAvailable: () => mocks.assistantsAvailable,
}));

vi.mock("./useResourceSearchCandidates", () => ({
  createGrantFingerprint: (grants: unknown[]) => JSON.stringify(grants),
  useResourceSearchCandidates: (options: {
    enabled: boolean;
    accessKey: string;
    query: string;
    searchPending?: boolean;
  }) => {
    mocks.indexOptions.push(options);
    return {
      candidates: mocks.indexCandidates,
      fallbackKinds: new Set(
        mocks.indexFallback
          ? [
              "assistant",
              "environment",
              "gateway",
              "mcp",
              "plugin",
              "rule",
              "skill",
            ]
          : mocks.failedKinds,
      ),
      metrics: {
        state: mocks.indexFallback ? "fallback" : "ready",
        searchRequestCount: options.enabled ? 1 : 0,
        searchInFlight: false,
        candidateCount: mocks.indexCandidates.length,
        complete: !mocks.indexFallback,
        truncated: false,
        truncatedKindCount: 0,
        payloadByteBucket: "under_10k",
        parseSearchDurationMs: 1,
      },
    };
  },
}));

vi.mock("./useGatewayConnectionCandidates", () => ({
  useGatewayConnectionCandidates: (options: { enabled: boolean }) => {
    mocks.gatewayCandidateOptions.push(options);
    return [];
  },
}));

vi.mock("./useAIDetectionCandidates", () => ({
  useAIDetectionCandidates: (options: { enabled: boolean; query: string }) => {
    mocks.aiDetectionOptions.push(options);
    return options.enabled
      ? [
          {
            id: "ai_detection:assistant:agent-one",
            kind: "ai_detection",
            title: "Agent One",
            detail: "Shadow AI",
            keywords: ["agent-one"],
            verbs: ["open"],
            group: "Detected AI Tools",
            run: () => undefined,
          },
        ]
      : [];
  },
}));

vi.mock("./useShadowMCPServerCandidates", () => ({
  useShadowMCPServerCandidates: (options: { enabled: boolean }) => {
    mocks.shadowMCPServerOptions.push(options);
    return options.enabled
      ? [
          {
            id: "shadow_mcp_server:notion",
            kind: "shadow_mcp_server",
            title: "Notion",
            detail: "Shadow MCP",
            keywords: [],
            verbs: ["open"],
            group: "Shadow MCP Servers",
            run: () => undefined,
          },
        ]
      : [];
  },
}));

function record(name: string, args: unknown[]) {
  (mocks.calls[name] ??= []).push(args);
}

vi.mock("@/pages/channels/api", () => ({
  channelsRequest: (...args: unknown[]) => mocks.channelsRequest(...args),
}));

vi.mock("@gram/client/react-query/mcpServers.js", () => ({
  useMcpServers: (...args: unknown[]) => {
    record("useMcpServers", args);
    return { data: { mcpServers: mocks.mcpServers } };
  },
  invalidateAllMcpServers: vi.fn(),
}));
vi.mock("@gram/client/react-query/metaMcpServers.js", () => ({
  useMetaMcpServers: (...args: unknown[]) => {
    record("useMetaMcpServers", args);
    return { data: { metaMcpServers: mocks.gateways } };
  },
}));
vi.mock("@gram/client/react-query/listMCPCatalog.js", () => ({
  useListMCPCatalog: (...args: unknown[]) => {
    record("useListMCPCatalog", args);
    return { data: { servers: mocks.catalogServers } };
  },
}));
vi.mock("@gram/client/react-query/publishStatus.js", () => ({
  usePublishStatus: (...args: unknown[]) => {
    record("usePublishStatus", args);
    return { data: mocks.publishStatus };
  },
  invalidateAllPublishStatus: mocks.invalidateAllPublishStatus,
}));
vi.mock("@gram/client/react-query/publishPlugins.js", () => ({
  usePublishPluginsMutation: () => ({ mutateAsync: mocks.publishPlugins }),
}));
vi.mock("@gram/client/react-query/updateMcpServer.js", () => ({
  useUpdateMcpServerMutation: () => ({ mutateAsync: mocks.updateMcpServer }),
}));
vi.mock("@gram/client/react-query/getMcpServer.js", () => ({
  buildGetMcpServerQuery: (_client: unknown, request: { id: string }) => ({
    queryKey: ["getMcpServer", request.id],
  }),
  invalidateAllGetMcpServer: vi.fn(),
}));
vi.mock("@gram/client/react-query/plugins.js", () => ({
  usePlugins: (...args: unknown[]) => {
    record("usePlugins", args);
    return { data: { plugins: [] } };
  },
  invalidateAllPlugins: vi.fn(),
}));
vi.mock("@gram/client/react-query/assistantsList.js", () => ({
  useAssistantsList: (...args: unknown[]) => {
    record("useAssistantsList", args);
    return { data: { assistants: [] } };
  },
}));
vi.mock("@gram/client/react-query/listEnvironments.js", () => ({
  useListEnvironments: (...args: unknown[]) => {
    record("useListEnvironments", args);
    return { data: { environments: [] } };
  },
}));
vi.mock("@gram/client/react-query/latestDeployment.js", () => ({
  useLatestDeployment: (...args: unknown[]) => {
    record("useLatestDeployment", args);
    return { data: { deployment: mocks.deployment } };
  },
}));
vi.mock("@gram/client/react-query/listDeployments.js", () => ({
  useListDeployments: (...args: unknown[]) => {
    record("useListDeployments", args);
    return { data: { items: [] } };
  },
}));
vi.mock("@gram/client/react-query/riskListPolicies.js", () => ({
  useRiskListPolicies: (...args: unknown[]) => {
    record("useRiskListPolicies", args);
    return { data: { policies: mocks.policies } };
  },
}));
vi.mock("@gram/client/react-query/riskListCustomDetectionRules.js", () => ({
  useRiskListCustomDetectionRules: (...args: unknown[]) => {
    record("useRiskListCustomDetectionRules", args);
    return { data: { rules: mocks.rules } };
  },
}));
vi.mock("@gram/client/react-query/listMcpApprovalRequests.js", () => ({
  useListMcpApprovalRequests: (...args: unknown[]) => {
    record("useListMcpApprovalRequests", args);
    return { data: { requests: [] } };
  },
}));
vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: (...args: unknown[]) => {
    record("useMembers", args);
    return { data: { members: mocks.members } };
  },
}));
vi.mock("@gram/client/react-query/sessionInfo.js", () => ({
  useSessionInfo: (...args: unknown[]) => {
    record("useSessionInfo", args);
    return {
      data: {
        result: {
          organizations: mocks.organizations,
          activeOrganizationId: mocks.activeOrganizationId,
        },
      },
    };
  },
}));

// The real form builder and toast copy run here: the update endpoint replaces
// the whole record, so the tests must see every carried-over field, not a
// stand-in shape the real code never sends.
vi.mock("@/lib/mcp-server-visibility", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/mcp-server-visibility")>()),
  invalidateMcpServerQueries: mocks.invalidateMcpServerQueries,
}));
vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({
    fetchQuery: mocks.fetchQuery,
    clear: mocks.clearQueryCache,
  }),
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-acme", slug: mocks.orgSlug ?? "acme" }),
  useSession: () => ({ user: { id: "user_example" } }),
  useIsPlatformAdmin: () => false,
  useProject: () => ({ id: "project-default", slug: "default" }),
}));
vi.mock("@/hooks/usePluginWriteAccess", () => ({
  usePluginWriteAccess: () => mocks.pluginWriteAccess,
}));
vi.mock("@/contexts/Telemetry", () => ({
  useTelemetryContext: () => ({
    featureFlags: { status: "ready" },
    telemetry: {
      isFeatureEnabled: (flag: string) => mocks.flags.includes(flag),
    },
  }),
  useTelemetry: () => ({
    isFeatureEnabled: (flag: string) => mocks.flags.includes(flag),
  }),
}));
vi.mock("sonner", () => ({
  toast: { success: mocks.toastSuccess, error: mocks.toastError },
}));
vi.mock("react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("react-router")>()),
  useNavigate: () => mocks.navigate,
  useLocation: () => ({ pathname: "/", search: "" }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({
    orgSlug: mocks.orgSlug,
    projectSlug: mocks.inProject ? "default" : undefined,
  }),
  useProjectSlugForRequests: () => "default",
  useSdkClient: () => ({}),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    grants: mocks.grants,
    can: (check: { scope: string; resourceId: string }) => {
      mocks.readChecks.push(check);
      return (
        check.resourceId === "org-acme" && mocks.scopes.includes(check.scope)
      );
    },
    hasAnyScope: (scopes: string[], resourceId?: string) => {
      mocks.rbacCalls.push({ fn: "hasAnyScope", scopes, resourceId });
      return scopes.some((scope) => mocks.scopes.includes(scope));
    },
    hasScope: (scope: string, resourceId?: string) => {
      mocks.rbacCalls.push({ fn: "hasScope", scopes: [scope], resourceId });
      if (!mocks.scopes.includes(scope)) return false;
      if (scope !== "mcp:write" || !mocks.mcpWriteResourceIds) return true;
      return !resourceId || mocks.mcpWriteResourceIds.includes(resourceId);
    },
  }),
}));
// The source hooks have their own query/navigation tests. Keep this suite
// focused on launcher wiring and permission gates.
vi.mock("./useMcpSignInCandidates", () => ({
  useMcpSignInCandidates: (options: {
    enabled: boolean;
    canReadSettings: boolean;
  }) => {
    mocks.mcpSignInOptions.push(options);
    return options.enabled
      ? [{ id: "mcp-sign-in:provider", kind: "mcp_sign_in" }]
      : [];
  },
}));
vi.mock("./useSkillCandidates", () => ({
  useSkillCandidates: vi.fn(({ enabled }: { enabled: boolean }) => {
    record("useSkillsInfinite", [
      {},
      undefined,
      { enabled, throwOnError: false },
    ]);
    return enabled && mocks.includeNewResourceFixtures
      ? [
          {
            id: "skill:test",
            kind: "skill",
            title: "Test skill",
            detail: "Skill",
            keywords: [],
            verbs: ["open"],
            group: "Skills",
            run: () => {},
          },
        ]
      : [];
  }),
}));
vi.mock("./useAgentIdentityCandidates", () => ({
  useAgentIdentityCandidates: vi.fn(({ enabled }: { enabled: boolean }) =>
    enabled && mocks.includeNewResourceFixtures
      ? [
          {
            id: "agent-identity:test",
            kind: "person",
            title: "Test agent",
            detail: "Agent identity",
            keywords: [],
            verbs: ["open"],
            group: "Identities",
            run: () => {},
          },
        ]
      : [],
  ),
}));
// Covered by its own test; here it only has to be wired in.
vi.mock("./usePlatformSetupCandidates", () => ({
  usePlatformSetupCandidates: vi.fn(
    ({ enabled, inProject }: { enabled: boolean; inProject?: boolean }) =>
      enabled && inProject !== false && mocks.includeNewResourceFixtures
        ? [
            {
              id: "platform-setup:github-actions",
              kind: "page",
              title: "Set up GitHub Actions",
              detail: "",
              keywords: [],
              verbs: ["open"],
              group: "Identities",
              run: () => {},
            },
          ]
        : [],
  ),
}));
vi.mock("./useManagedDeviceCandidates", () => ({
  useManagedDeviceCandidates: vi.fn(({ enabled }: { enabled: boolean }) =>
    enabled && mocks.includeNewResourceFixtures
      ? [
          {
            id: "managed-device:test",
            kind: "page",
            title: "Test device",
            detail: "Device",
            keywords: [],
            verbs: ["open"],
            group: "Devices",
            run: () => {},
          },
        ]
      : [],
  ),
}));
vi.mock("./useDeviceProfileCandidates", () => ({
  useDeviceProfileCandidates: vi.fn(({ enabled }: { enabled: boolean }) =>
    enabled
      ? [
          {
            id: "device-profile:test",
            kind: "page",
            title: "Contractors",
            detail: "Device profile",
            keywords: [],
            verbs: ["open"],
            group: "Device profiles",
            run: () => {},
          },
        ]
      : [],
  ),
}));
vi.mock("./useDataEncryptionKeyCandidates", () => ({
  useDataEncryptionKeyCandidates: vi.fn(({ enabled }: { enabled: boolean }) =>
    enabled
      ? [
          {
            id: "data-encryption-key:test",
            kind: "page",
            title: "Production data key",
            detail: "Data encryption key · Google Cloud KMS",
            keywords: [],
            verbs: ["open"],
            group: "Encryption keys",
            run: () => {},
          },
        ]
      : [],
  ),
}));
vi.mock("@/contexts/CommandPalette", () => ({
  useCommandPalette: () => ({ actions: mocks.actions }),
}));
vi.mock("../recentlyVisited", () => ({
  useRecentlyVisited: (...args: unknown[]) => {
    mocks.recentsArgs.push(args);
    return mocks.recents;
  },
  getRecentLabelOverride: () => undefined,
}));
import { useLauncherCandidates } from "./index";
import { useSkillCandidates } from "./useSkillCandidates";
import { useAgentIdentityCandidates } from "./useAgentIdentityCandidates";
import { useManagedDeviceCandidates } from "./useManagedDeviceCandidates";
import { useDeviceProfileCandidates } from "./useDeviceProfileCandidates";
import { useDataEncryptionKeyCandidates } from "./useDataEncryptionKeyCandidates";
import { usePlatformSetupCandidates } from "./usePlatformSetupCandidates";
import type { LauncherCandidate } from "./types";

const REMOTE = { remoteMcpServerId: "remote-1" };

function mcpServer(
  name: string,
  slug: string,
  visibility: "private" | "public" | "disabled",
) {
  return {
    id: `server-${slug}`,
    name,
    slug,
    visibility,
    environmentId: "env-1",
    ...REMOTE,
  };
}

const HOSTED_ROW = {
  id: "server-hosted",
  name: "Hosted",
  slug: "hosted-x1",
  toolsetId: "toolset-1",
  environmentId: "env-1",
  toolVariationsGroupId: "tvg-1",
  toolset: { id: "toolset-1", name: "Hosted", slug: "hosted" },
  hasEndpoint: true,
};

/** The options object every SDK list hook in this file receives. */
function optionsOf(args: unknown): {
  enabled?: boolean;
  throwOnError?: unknown;
} {
  return ((args as unknown[])[2] ?? {}) as {
    enabled?: boolean;
    throwOnError?: unknown;
  };
}

/** The request object (first argument) every SDK list hook receives. */
function requestOf(args: unknown): { gramProject?: string } | undefined {
  return (args as unknown[])[0] as { gramProject?: string } | undefined;
}

function renderCandidates(
  overrides: Partial<Parameters<typeof useLauncherCandidates>[0]> = {},
) {
  return renderHook(() =>
    useLauncherCandidates({
      enabled: true,
      inProject: mocks.inProject,
      recentsUserId: "user_1",
      orgSlug: "acme",
      projectSlug: mocks.inProject ? "default" : undefined,
      query: "resource",
      resourceSearchPending: false,
      ...overrides,
    }),
  );
}

/** Resource candidates of a kind, without their "· Inspect" actions. */
function byKind(list: LauncherCandidate[], kind: LauncherCandidate["kind"]) {
  return list.filter((c) => c.kind === kind && !c.id.includes("-inspect:"));
}

function inspectActions(list: LauncherCandidate[]) {
  return list.filter((c) => c.id.includes("-inspect:"));
}

function catalogServer(title: string | undefined, registrySpecifier: string) {
  return { title, registrySpecifier, registryId: "registry-1" };
}

function project(name: string, slug: string) {
  return { id: `project-${slug}`, name, slug };
}

/** The organization the tests run in, holding `projects`. */
function acme(projects: ReturnType<typeof project>[]) {
  return { id: "org-acme", slug: "acme", name: "Acme", projects };
}

beforeEach(() => {
  mocks.assistantsAvailable = true;
  mocks.scopes = [];
  mocks.grants = [];
  mocks.indexFallback = true;
  mocks.failedKinds = [];
  mocks.indexCandidates = [];
  mocks.indexOptions = [];
  mocks.includeNewResourceFixtures = false;
  mocks.mcpWriteResourceIds = null;
  mocks.inProject = true;
  mocks.orgSlug = "acme";
  mocks.organizations = [];
  mocks.activeOrganizationId = "org-acme";
  mocks.pluginWriteAccess = false;
  mocks.rbacCalls = [];
  mocks.readChecks = [];
  mocks.mcpServers = [];
  mocks.gateways = [];
  mocks.catalogServers = [];
  mocks.publishStatus = undefined;
  mocks.deployment = undefined;
  mocks.rules = [];
  mocks.members = [];
  mocks.actions = [];
  mocks.recents = [];
  mocks.recentsArgs = [];
  mocks.calls = {};
  mocks.mcpSignInOptions = [];
  mocks.latestServers = {};
  mocks.flags = [];
  mocks.policies = [];
  vi.clearAllMocks();
  // The pre-update refetch answers with the freshest row known for the id:
  // an explicit "latest" fixture, else the cached list row.
  mocks.fetchQuery.mockImplementation(
    async ({ queryKey }: { queryKey: [string, string] }) =>
      mocks.latestServers[queryKey[1]] ??
      (mocks.mcpServers as Array<{ id: string }>).find(
        (server) => server.id === queryKey[1],
      ),
  );
  mocks.invalidateMcpServerQueries.mockResolvedValue(undefined);
  mocks.invalidateAllPublishStatus.mockResolvedValue(undefined);
});
afterEach(cleanup);

describe("MCP sign-in registration", () => {
  it.each([
    {
      scopes: ["project:read"],
      overrides: {},
      enabled: true,
      canReadSettings: false,
    },
    {
      scopes: ["org:read", "project:read"],
      overrides: {},
      enabled: true,
      canReadSettings: true,
    },
    {
      scopes: ["org:admin", "project:read"],
      overrides: {},
      enabled: true,
      canReadSettings: true,
    },
    {
      scopes: ["org:read"],
      overrides: {},
      enabled: false,
      canReadSettings: true,
    },
    {
      scopes: ["project:read"],
      overrides: { inProject: false },
      enabled: false,
      canReadSettings: false,
    },
    {
      scopes: ["project:read"],
      overrides: { enabled: false },
      enabled: false,
      canReadSettings: false,
    },
    {
      scopes: ["project:read"],
      overrides: { query: "" },
      enabled: false,
      canReadSettings: false,
    },
  ])(
    "wires issuer discovery with $scopes and $overrides",
    ({ scopes, overrides, enabled, canReadSettings }) => {
      mocks.scopes = scopes;
      mocks.indexFallback = false;
      const { result } = renderCandidates(overrides);
      expect(mocks.mcpSignInOptions.at(-1)).toEqual({
        enabled,
        canReadSettings,
      });
      expect(byKind(result.current, "mcp_sign_in")).toHaveLength(
        enabled ? 1 : 0,
      );
    },
  );
});

describe("useGatewayCandidates", () => {
  beforeEach(() => {
    mocks.scopes = ["mcp:read"];
  });

  it("lists each gateway by name, findable by id, and opens its overview", () => {
    mocks.gateways = [
      { id: "gateway-1", name: "Support Gateway", memberCount: 3 },
      { id: "gateway-2", name: "Empty Gateway", memberCount: 1 },
    ];
    const { result } = renderCandidates();

    const gateways = byKind(result.current, "gateway");
    expect(gateways.map((c) => [c.title, c.detail])).toEqual([
      ["Support Gateway", "MCP gateway · 3 servers"],
      ["Empty Gateway", "MCP gateway · 1 server"],
    ]);
    expect(gateways[0]?.keywords).toContain("gateway-1");
    expect(gateways[0]?.verbs).toEqual(["open"]);
    void gateways[0]?.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/default/mcp/gateway/gateway-1/overview",
    );
  });

  it("offers an Inspect action per gateway that opens its Inspect tab", () => {
    mocks.gateways = [
      { id: "gateway-1", name: "Support Gateway" },
      { id: "gateway-2", name: "Sales Gateway" },
    ];
    const { result } = renderCandidates();

    const actions = inspectActions(result.current);
    expect(actions.map((c) => c.id)).toEqual([
      "gateway-inspect:gateway-1",
      "gateway-inspect:gateway-2",
    ]);
    const [inspect] = actions;
    expect(inspect?.kind).toBe("gateway");
    expect(inspect?.title).toBe("Support Gateway · Inspect");
    expect(inspect?.keywords).toEqual(
      expect.arrayContaining(["gateway-1", "inspect", "tools"]),
    );
    expect(inspect?.verbs).toEqual(["open"]);
    void inspect?.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/default/mcp/gateway/gateway-1/inspect",
    );
  });

  it("stays hidden, and does not fetch, without mcp:read or mcp:write", () => {
    mocks.scopes = ["project:read"];
    mocks.gateways = [{ id: "gateway-1", name: "Support Gateway" }];
    const { result } = renderCandidates();

    expect(byKind(result.current, "gateway")).toHaveLength(0);
    expect(inspectActions(result.current)).toHaveLength(0);
    for (const args of mocks.calls["useMetaMcpServers"] ?? []) {
      expect(optionsOf(args).enabled).toBe(false);
    }
  });

  it("checks MCP access on the active project, not on any resource", () => {
    mocks.gateways = [{ id: "gateway-1", name: "Support Gateway" }];
    renderCandidates();

    expect(mocks.rbacCalls).toContainEqual({
      fn: "hasAnyScope",
      scopes: ["mcp:read", "mcp:write"],
      resourceId: "project-default",
    });
  });

  it("is absent outside a project", () => {
    mocks.inProject = false;
    mocks.gateways = [{ id: "gateway-1", name: "Support Gateway" }];
    const { result } = renderCandidates();

    expect(byKind(result.current, "gateway")).toHaveLength(0);
    for (const args of mocks.calls["useMetaMcpServers"] ?? []) {
      expect(optionsOf(args).enabled).toBe(false);
    }
  });
});

describe("useMcpServerCandidates", () => {
  // The MCP page opens for mcp:read or mcp:write; every test here holds the
  // reader scope and adds mcp:write where the verbs need it.
  beforeEach(() => {
    mocks.scopes = ["mcp:read"];
  });

  it("offers an Inspect action per proxied server that opens its Inspect tab", () => {
    mocks.mcpServers = [
      mcpServer("Slack", "slack-a1", "private"),
      mcpServer("Jira", "jira-b2", "disabled"),
    ];
    const { result } = renderCandidates();

    const actions = inspectActions(result.current);
    expect(actions.map((c) => c.id)).toEqual([
      "mcp-inspect:server-slack-a1",
      "mcp-inspect:server-jira-b2",
    ]);
    const [inspect] = actions;
    expect(inspect?.kind).toBe("mcp_server");
    expect(inspect?.title).toBe("Slack · Inspect");
    expect(inspect?.keywords).toEqual(
      expect.arrayContaining(["slack-a1", "inspect", "tools"]),
    );
    // Inspect only reads, so writers get no enable/disable on it either.
    expect(inspect?.verbs).toEqual(["open"]);
    void inspect?.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/default/mcp/slack-a1/inspect",
    );
  });

  // Mirrors the tab: an unproxied server's page has no Inspect tab.
  it("offers no Inspect action for an unproxied server", () => {
    mocks.mcpServers = [
      {
        ...mcpServer("Slack", "slack-a1", "private"),
        unproxiedMcpServerId: "unproxied-1",
      },
    ];
    const { result } = renderCandidates();

    expect(byKind(result.current, "mcp_server")).toHaveLength(1);
    expect(inspectActions(result.current)).toHaveLength(0);
  });

  it("reads visibility into detail and offers only open without mcp:write", () => {
    mocks.mcpServers = [
      mcpServer("Slack", "slack-a1", "private"),
      mcpServer("Jira", "jira-b2", "disabled"),
    ];
    const { result } = renderCandidates();
    const [slack, jira] = byKind(result.current, "mcp_server");

    expect(slack?.detail).toBe("MCP server · enabled");
    expect(jira?.detail).toBe("MCP server · disabled");
    expect(slack?.verbs).toEqual(["open"]);
    expect(jira?.verbs).toEqual(["open"]);
  });

  it("attaches disable to enabled servers and enable to disabled ones for writers", () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [
      mcpServer("Slack", "slack-a1", "private"),
      mcpServer("Jira", "jira-b2", "disabled"),
    ];
    const { result } = renderCandidates();
    const [slack, jira] = byKind(result.current, "mcp_server");

    expect(slack?.verbs).toEqual(["open", "disable"]);
    expect(jira?.verbs).toEqual(["open", "enable"]);
  });

  // The page gates the same control per server (`RequireScope resourceId`),
  // so a grant scoped to one server must not attach verbs to every server.
  it("attaches enable/disable only to servers the mcp:write grant covers", () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpWriteResourceIds = ["server-slack-a1"];
    mocks.mcpServers = [
      mcpServer("Slack", "slack-a1", "private"),
      mcpServer("Jira", "jira-b2", "disabled"),
    ];
    const { result } = renderCandidates();
    const [slack, jira] = byKind(result.current, "mcp_server");

    expect(slack?.verbs).toEqual(["open", "disable"]);
    expect(jira?.verbs).toEqual(["open"]);
  });

  it("names a canonical wrapper by its toolset and opens its server page", async () => {
    mocks.mcpServers = [
      {
        ...HOSTED_ROW,
        id: "toolset-1",
        name: "Hosted wrapper",
        toolset: { ...HOSTED_ROW.toolset, name: "Hosted tools" },
        platformEndpointSlug: "acme-renamed-address",
        visibility: "private",
      },
    ];
    const { result } = renderCandidates();
    const [hosted] = byKind(result.current, "mcp_server");

    expect(hosted?.title).toBe("Hosted tools");
    expect(hosted?.keywords).toContain("hosted");
    expect(hosted?.keywords).toContain("acme-renamed-address");
    await act(async () => {
      await hosted?.run("open");
    });
    expect(mocks.navigate).toHaveBeenCalledExactlyOnceWith(
      "/acme/projects/default/mcp/hosted-x1/overview",
    );
  });

  it("opens the hosting server of a toolset with no canonical wrapper under its own name", async () => {
    mocks.mcpServers = [
      {
        ...HOSTED_ROW,
        name: "Hosted wrapper",
        toolset: {
          ...HOSTED_ROW.toolset,
          name: "Hosted tools",
          hostingMcpServerId: "server-hosted",
        },
        visibility: "private",
      },
    ];
    const { result } = renderCandidates();
    const [hosted] = byKind(result.current, "mcp_server");

    expect(hosted?.title).toBe("Hosted wrapper");
    await act(async () => {
      await hosted?.run("open");
    });
    expect(mocks.navigate).toHaveBeenCalledExactlyOnceWith(
      "/acme/projects/default/mcp/hosted-x1/overview",
    );
  });

  // Without the summary there is no toolset slug; the server page redirects.
  it("opens a canonical wrapper without a toolset summary on the server page", async () => {
    mocks.mcpServers = [
      {
        ...HOSTED_ROW,
        id: "toolset-1",
        toolset: undefined,
        visibility: "private",
      },
    ];
    const { result } = renderCandidates();
    const [hosted] = byKind(result.current, "mcp_server");

    expect(hosted?.title).toBe("Hosted");
    await act(async () => {
      await hosted?.run("open");
    });
    expect(mocks.navigate).toHaveBeenCalledExactlyOnceWith(
      "/acme/projects/default/mcp/hosted-x1/overview",
    );
  });

  it("reads and flips a hosted server's visibility on its mcp_servers row", async () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [{ ...HOSTED_ROW, visibility: "disabled" }];
    mocks.updateMcpServer.mockResolvedValue({});
    const { result } = renderCandidates();
    const servers = byKind(result.current, "mcp_server");
    expect(servers).toHaveLength(1);
    const [hosted] = servers;

    expect(hosted?.detail).toBe("MCP server · disabled");
    expect(hosted?.verbs).toEqual(["open", "enable"]);

    // A non-canonical wrapper is its own server.
    await act(async () => {
      await hosted?.run("open");
    });
    expect(mocks.navigate).toHaveBeenCalledExactlyOnceWith(
      "/acme/projects/default/mcp/hosted-x1/overview",
    );

    await act(async () => {
      await hosted?.run("enable");
    });
    // The whole record is carried over; only visibility changes.
    expect(mocks.updateMcpServer).toHaveBeenCalledWith({
      request: {
        updateMcpServerForm: expect.objectContaining({
          id: "server-hosted",
          visibility: "private",
          name: "Hosted",
          toolsetId: "toolset-1",
          environmentId: "env-1",
          toolVariationsGroupId: "tvg-1",
        }),
      },
    });
    expect(mocks.toastSuccess).toHaveBeenCalledWith(
      "MCP server enabled",
      expect.objectContaining({
        action: expect.objectContaining({ label: "Undo" }),
      }),
    );
  });

  it("sends hosted server enables to the server page", async () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [
      {
        ...HOSTED_ROW,
        id: "toolset-1",
        environmentId: undefined,
        visibility: "disabled",
      },
    ];
    mocks.updateMcpServer.mockResolvedValue({});
    const { result } = renderCandidates();
    const [hosted] = byKind(result.current, "mcp_server");

    await act(async () => {
      await hosted?.run("enable");
    });
    expect(mocks.updateMcpServer).not.toHaveBeenCalled();
    expect(mocks.navigate).toHaveBeenCalledExactlyOnceWith(
      "/acme/projects/default/mcp/hosted-x1/overview",
    );
  });

  // A hosted server is granted under its toolset id (the server resolves the
  // grant the same way), so a grant naming the toolset attaches the verbs and
  // one naming an unrelated server does not.
  it("scopes a hosted server's verbs to the grant covering its toolset", () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [{ ...HOSTED_ROW, visibility: "private" }];

    mocks.mcpWriteResourceIds = ["toolset-1"];
    const covered = renderCandidates();
    const [hostedCovered] = byKind(covered.result.current, "mcp_server");
    expect(hostedCovered?.detail).toBe("MCP server · enabled");
    expect(hostedCovered?.verbs).toEqual(["open", "disable"]);

    mocks.mcpWriteResourceIds = ["server-other"];
    const uncovered = renderCandidates();
    const [hostedUncovered] = byKind(uncovered.result.current, "mcp_server");
    expect(hostedUncovered?.verbs).toEqual(["open"]);
  });

  // The wrapper row's own id is not what the grant names for a hosted server.
  it("does not attach verbs to a hosted server for a grant naming only its wrapper row", () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpWriteResourceIds = ["server-hosted"];
    mocks.mcpServers = [{ ...HOSTED_ROW, visibility: "private" }];
    const { result } = renderCandidates();
    const [hosted] = byKind(result.current, "mcp_server");

    expect(hosted?.verbs).toEqual(["open"]);
  });

  it("lists the canonical wrapper and extra wrappers with endpoints, hiding the rest", () => {
    mocks.mcpServers = [
      { ...HOSTED_ROW, visibility: "private" },
      {
        ...HOSTED_ROW,
        id: "server-hosted-2",
        slug: "hosted-x2",
        visibility: "private",
        hasEndpoint: false,
      },
      { ...HOSTED_ROW, id: "toolset-1", slug: "hosted", visibility: "public" },
      mcpServer("Slack", "slack-a1", "private"),
    ];
    const { result } = renderCandidates();
    const servers = byKind(result.current, "mcp_server");

    expect(servers.map((server) => server.id).sort()).toEqual([
      "mcp:server-hosted",
      "mcp:server-slack-a1",
      "mcp:toolset-1",
    ]);
  });

  it("navigates on open and flips visibility on disable", async () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [mcpServer("Slack", "slack-a1", "private")];
    mocks.updateMcpServer.mockResolvedValue({});
    const { result } = renderCandidates();
    const [slack] = byKind(result.current, "mcp_server");

    await act(async () => {
      await slack?.run("open");
    });
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/default/mcp/slack-a1/overview",
    );

    await act(async () => {
      await slack?.run("disable");
    });
    // The update replaces the whole record, so the backend ids and the
    // environment ride along unchanged.
    expect(mocks.updateMcpServer).toHaveBeenCalledWith({
      request: {
        updateMcpServerForm: expect.objectContaining({
          id: "server-slack-a1",
          visibility: "disabled",
          name: "Slack",
          remoteMcpServerId: "remote-1",
          environmentId: "env-1",
        }),
      },
    });
    expect(mocks.invalidateMcpServerQueries).toHaveBeenCalled();
    expect(mocks.toastSuccess).toHaveBeenCalledWith(
      "MCP server disabled",
      expect.objectContaining({
        action: expect.objectContaining({ label: "Undo" }),
      }),
    );
  });

  // The MCP page's gate: without a reader or writer scope the listing is not
  // reachable, so the palette neither shows nor fetches it.
  it("stays hidden, and does not fetch, without mcp:read or mcp:write", () => {
    mocks.scopes = ["project:read"];
    mocks.mcpServers = [mcpServer("Slack", "slack-a1", "private")];
    const { result } = renderCandidates();

    expect(byKind(result.current, "mcp_server")).toHaveLength(0);
    for (const name of ["useMcpServers"]) {
      for (const args of mocks.calls[name] ?? []) {
        expect(optionsOf(args).enabled, name).toBe(false);
      }
    }
  });

  // The update replaces the whole record, so it must be built from the row as
  // it is now: a name or environment changed since the list was cached would
  // otherwise be overwritten with the stale values.
  it("builds the update from a freshly fetched row, not the cached one", async () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [mcpServer("Slack", "slack-a1", "private")];
    mocks.latestServers["server-slack-a1"] = {
      ...mcpServer("Slack (renamed)", "slack-a1", "private"),
      environmentId: "env-2",
    };
    mocks.updateMcpServer.mockResolvedValue({});
    const { result } = renderCandidates();
    const [slack] = byKind(result.current, "mcp_server");

    await act(async () => {
      await slack?.run("disable");
    });
    expect(mocks.fetchQuery).toHaveBeenCalledWith(
      expect.objectContaining({
        queryKey: ["getMcpServer", "server-slack-a1"],
        staleTime: 0,
      }),
    );
    expect(mocks.updateMcpServer).toHaveBeenCalledWith({
      request: {
        updateMcpServerForm: expect.objectContaining({
          id: "server-slack-a1",
          visibility: "disabled",
          name: "Slack (renamed)",
          environmentId: "env-2",
        }),
      },
    });
  });

  it("undoes a disable back to the visibility the server actually had", async () => {
    mocks.scopes = ["mcp:write"];
    // Public, not private: the opposite of "disable" would restore the wrong
    // one, which is why Undo replays the visibility the row actually had.
    mocks.mcpServers = [mcpServer("Slack", "slack-a1", "public")];
    mocks.updateMcpServer.mockResolvedValue({});
    const { result } = renderCandidates();
    const [slack] = byKind(result.current, "mcp_server");

    await act(async () => {
      await slack?.run("disable");
    });
    expect(mocks.updateMcpServer).toHaveBeenCalledWith({
      request: {
        updateMcpServerForm: expect.objectContaining({
          id: "server-slack-a1",
          visibility: "disabled",
        }),
      },
    });

    const [, options] = mocks.toastSuccess.mock.calls.at(-1) as [
      string,
      { action: { onClick: () => void } },
    ];
    // The refetch now answers with the row as the disable left it.
    mocks.latestServers["server-slack-a1"] = mcpServer(
      "Slack",
      "slack-a1",
      "disabled",
    );
    mocks.updateMcpServer.mockClear();
    await act(async () => {
      options.action.onClick();
    });

    expect(mocks.updateMcpServer).toHaveBeenCalledWith({
      request: {
        updateMcpServerForm: expect.objectContaining({
          id: "server-slack-a1",
          visibility: "public",
        }),
      },
    });
    // The undo does not offer an undo of its own.
    expect(mocks.toastSuccess).toHaveBeenLastCalledWith(
      "MCP server set to public",
      undefined,
    );
  });

  it("surfaces a failed undo without an unhandled rejection", async () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [mcpServer("Slack", "slack-a1", "private")];
    mocks.updateMcpServer.mockResolvedValue({});
    const { result } = renderCandidates();
    const [slack] = byKind(result.current, "mcp_server");

    await act(async () => {
      await slack?.run("disable");
    });
    const [, options] = mocks.toastSuccess.mock.calls.at(-1) as [
      string,
      { action: { onClick: () => void } },
    ];

    mocks.latestServers["server-slack-a1"] = mcpServer(
      "Slack",
      "slack-a1",
      "disabled",
    );
    mocks.updateMcpServer.mockRejectedValue(new Error("boom"));
    await act(async () => {
      options.action.onClick();
    });

    expect(mocks.toastError).toHaveBeenCalledWith("boom");
  });

  it("skips the update when the fresh row already has the requested visibility", async () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [mcpServer("Slack", "slack-a1", "private")];
    mocks.latestServers["server-slack-a1"] = mcpServer(
      "Slack",
      "slack-a1",
      "disabled",
    );
    const { result } = renderCandidates();
    const [slack] = byKind(result.current, "mcp_server");

    await act(async () => {
      await slack?.run("disable");
    });
    expect(mocks.updateMcpServer).not.toHaveBeenCalled();
    expect(mocks.invalidateMcpServerQueries).toHaveBeenCalled();
    // Nothing changed, so there is nothing to undo.
    expect(mocks.toastSuccess).toHaveBeenCalledWith(
      "MCP server disabled",
      undefined,
    );
  });

  it("toasts and rethrows when the pre-update fetch fails", async () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [mcpServer("Jira", "jira-b2", "disabled")];
    mocks.fetchQuery.mockRejectedValue(new Error("offline"));
    const { result } = renderCandidates();
    const [jira] = byKind(result.current, "mcp_server");

    await expect(jira?.run("enable")).rejects.toThrow("offline");
    expect(mocks.updateMcpServer).not.toHaveBeenCalled();
    expect(mocks.toastError).toHaveBeenCalledWith("offline");
  });

  it("toasts and rethrows when the visibility update fails", async () => {
    mocks.scopes = ["mcp:write"];
    mocks.mcpServers = [mcpServer("Jira", "jira-b2", "disabled")];
    mocks.updateMcpServer.mockRejectedValue(new Error("boom"));
    const { result } = renderCandidates();
    const [jira] = byKind(result.current, "mcp_server");

    await expect(jira?.run("enable")).rejects.toThrow("boom");
    expect(mocks.toastError).toHaveBeenCalledWith("boom");
    expect(mocks.toastSuccess).not.toHaveBeenCalled();
  });
});

describe("useCatalogCandidates", () => {
  beforeEach(() => {
    mocks.scopes = ["project:read"];
  });

  it("lists catalog entries with the specifier as detail and keyword", () => {
    mocks.catalogServers = [
      catalogServer("Datadog", "com.datadoghq/datadog"),
      catalogServer("Notion", "com.notion/notion"),
    ];
    const { result } = renderCandidates();
    const [datadog, notion] = byKind(result.current, "catalog");

    expect(datadog?.id).toBe("catalog:com.datadoghq/datadog");
    expect(datadog?.title).toBe("Datadog");
    expect(datadog?.detail).toBe("Catalog entry · com.datadoghq/datadog");
    expect(datadog?.keywords).toContain("com.datadoghq/datadog");
    expect(datadog?.verbs).toEqual(["open"]);
    expect(datadog?.group).toBe("MCP Catalog");
    expect(notion?.title).toBe("Notion");
  });

  // The distinction the group exists to make: a name a project already runs
  // and offers in the catalog yields one row of each kind, and what you
  // already run reads first.
  it("keeps catalog entries apart from, and after, servers the project runs", () => {
    mocks.scopes = ["project:read", "mcp:read"];
    mocks.mcpServers = [mcpServer("Datadog", "datadog-a1b2c3", "private")];
    mocks.catalogServers = [catalogServer("Datadog", "com.datadoghq/datadog")];
    const { result } = renderCandidates();
    const datadogs = result.current.filter((c) => c.title === "Datadog");

    expect(datadogs.map((c) => c.kind)).toEqual(["mcp_server", "catalog"]);
  });

  it("opens the catalog entry's detail page on open", () => {
    mocks.catalogServers = [catalogServer("Datadog", "com.datadoghq/datadog")];
    const { result } = renderCandidates();
    const [datadog] = byKind(result.current, "catalog");

    void datadog?.run("open");
    expect(mocks.navigate).toHaveBeenCalledExactlyOnceWith(
      `/acme/projects/default/mcp/catalog/${encodeURIComponent("com.datadoghq/datadog")}`,
    );
  });

  // Standing in as the title, the specifier is not repeated in the detail.
  it("falls back to the specifier when the registry publishes no title", () => {
    mocks.catalogServers = [catalogServer(undefined, "io.github.acme/widgets")];
    const { result } = renderCandidates();
    const [widgets] = byKind(result.current, "catalog");

    expect(widgets?.title).toBe("io.github.acme/widgets");
    expect(widgets?.detail).toBe("Catalog entry");
  });

  // The detail route is addressed by specifier alone and resolves the first
  // match, so a second registry publishing the same server would otherwise add
  // an identical-looking row that leads to the very same page.
  it("offers one row per specifier when two registries publish the same server", () => {
    mocks.catalogServers = [
      catalogServer("Datadog", "com.datadoghq/datadog"),
      {
        ...catalogServer("Datadog", "com.datadoghq/datadog"),
        registryId: "registry-2",
      },
    ];
    const { result } = renderCandidates();

    expect(byKind(result.current, "catalog")).toHaveLength(1);
  });

  it("stays hidden, and does not fetch, without project:read", () => {
    mocks.scopes = [];
    mocks.catalogServers = [catalogServer("Datadog", "com.datadoghq/datadog")];
    const { result } = renderCandidates();

    expect(byKind(result.current, "catalog")).toHaveLength(0);
    for (const args of mocks.calls["useListMCPCatalog"] ?? []) {
      const options = (args as unknown[])[2] as { enabled?: boolean };
      expect(options?.enabled).toBe(false);
    }
  });

  // listCatalog requires project:read. Fetching for a writer who lacks it
  // would fire a request the backend refuses.
  it("stays hidden for a writer without project:read", () => {
    mocks.scopes = ["mcp:write"];
    mocks.catalogServers = [catalogServer("Datadog", "com.datadoghq/datadog")];
    const { result } = renderCandidates();

    expect(byKind(result.current, "catalog")).toHaveLength(0);
  });
  it("is absent outside a project", () => {
    mocks.inProject = false;
    mocks.catalogServers = [catalogServer("Datadog", "com.datadoghq/datadog")];
    const { result } = renderCandidates();

    expect(byKind(result.current, "catalog")).toHaveLength(0);
  });
});

describe("useMarketplaceCandidate", () => {
  it("is absent until the publish status resolves", () => {
    const { result } = renderCandidates();
    expect(byKind(result.current, "marketplace")).toHaveLength(0);
  });

  it("is absent outside a project", () => {
    mocks.inProject = false;
    mocks.publishStatus = { configured: true, connected: true, upToDate: true };
    const { result } = renderCandidates();
    expect(byKind(result.current, "marketplace")).toHaveLength(0);
  });

  it("describes unpublished changes and offers publish to org admins", () => {
    mocks.scopes = ["org:admin"];
    mocks.publishStatus = {
      configured: true,
      connected: true,
      upToDate: false,
    };
    const { result } = renderCandidates();
    const [marketplace] = byKind(result.current, "marketplace");

    expect(marketplace?.id).toBe("marketplace");
    expect(marketplace?.title).toBe("Plugin marketplace");
    expect(marketplace?.detail).toBe(
      "Plugin marketplace · unpublished changes",
    );
    expect(marketplace?.verbs).toEqual(["open", "publish"]);
  });

  it("stays open-only without org:admin", () => {
    mocks.publishStatus = { configured: true, connected: true, upToDate: true };
    const { result } = renderCandidates();
    const [marketplace] = byKind(result.current, "marketplace");

    expect(marketplace?.detail).toBe("Plugin marketplace · up to date");
    expect(marketplace?.verbs).toEqual(["open"]);
  });

  // `upToDate` is tri-state: a connected legacy project can report no
  // freshness at all, and that must not read as current.
  it("reads unknown publish freshness as connected, not up to date", () => {
    mocks.publishStatus = { configured: true, connected: true };
    const { result } = renderCandidates();
    const [marketplace] = byKind(result.current, "marketplace");

    expect(marketplace?.detail).toBe("Plugin marketplace · connected");
  });

  it("stays open-only when not connected, even for admins", () => {
    mocks.scopes = ["org:admin"];
    mocks.publishStatus = { configured: true, connected: false };
    const { result } = renderCandidates();
    const [marketplace] = byKind(result.current, "marketplace");

    expect(marketplace?.detail).toBe("Plugin marketplace · not connected");
    expect(marketplace?.verbs).toEqual(["open"]);
  });

  it("opens the plugins page and publishes with no collaborators", async () => {
    mocks.scopes = ["org:admin"];
    mocks.publishStatus = {
      configured: true,
      connected: true,
      upToDate: false,
    };
    mocks.publishPlugins.mockResolvedValue({ repoUrl: "https://example.test" });
    const { result } = renderCandidates();
    const [marketplace] = byKind(result.current, "marketplace");

    await act(async () => {
      await marketplace?.run("open");
    });
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/default/plugins",
    );

    await act(async () => {
      await marketplace?.run("publish");
    });
    expect(mocks.publishPlugins).toHaveBeenCalledWith({
      security: { sessionHeaderGramSession: "" },
      request: { publishPluginsRequestBody: { githubUsernames: [] } },
    });
    expect(mocks.invalidateAllPublishStatus).toHaveBeenCalled();
    expect(mocks.toastSuccess).toHaveBeenCalledWith(
      "Plugins published to GitHub",
    );
  });

  it("toasts and rethrows when publishing fails", async () => {
    mocks.scopes = ["org:admin"];
    mocks.publishStatus = {
      configured: true,
      connected: true,
      upToDate: false,
    };
    mocks.publishPlugins.mockRejectedValue(new Error("nope"));
    const { result } = renderCandidates();
    const [marketplace] = byKind(result.current, "marketplace");

    await expect(marketplace?.run("publish")).rejects.toThrow("nope");
    expect(mocks.toastError).toHaveBeenCalledWith(
      "Failed to publish plugins to GitHub",
    );
  });
});

describe("usePersonCandidates", () => {
  it("yields person candidates for org readers in the organization shell", () => {
    mocks.inProject = false;
    mocks.scopes = ["org:read"];
    mocks.members = [
      {
        id: "m1",
        name: "Ada",
        email: "ada@example.test",
        roleIds: ["admin"],
        directoryRoleIds: [],
      },
    ];
    const { result } = renderCandidates();
    const [ada] = byKind(result.current, "person");

    expect(ada?.kind).toBe("person");
    expect(ada?.title).toBe("Ada");
    expect(ada?.detail).toBe("Member · admin");
    expect(ada?.keywords).toContain("ada@example.test");
    expect(ada?.verbs).toEqual(["open"]);
  });

  it("yields no person candidates without an org scope", () => {
    mocks.members = [
      {
        id: "m1",
        name: "Ada",
        email: "ada@example.test",
        roleIds: [],
        directoryRoleIds: [],
      },
    ];
    const { result } = renderCandidates();
    expect(byKind(result.current, "person")).toHaveLength(0);
  });
});

describe("useProjectCandidates", () => {
  // Read off the session rather than projects.list: the response the app
  // boots on already carries the caller's projects, so the group costs no
  // request of its own and offers exactly what the workspace switcher offers.
  it("lists the organization's projects in slug order", () => {
    mocks.organizations = [
      acme([project("Widgets", "widgets"), project("Billing", "billing")]),
    ];
    const { result } = renderCandidates();
    const projects = byKind(result.current, "project");

    expect(projects.map((c) => c.title)).toEqual(["Billing", "Widgets"]);
    expect(projects.map((c) => c.group)).toEqual(["Projects", "Projects"]);
    expect(projects.map((c) => c.verbs)).toEqual([["open"], ["open"]]);
    expect(projects[0]?.id).toBe("project:project-billing");
  });

  it("yields nothing when the organization has no projects", () => {
    mocks.organizations = [acme([])];
    const { result } = renderCandidates();
    expect(byKind(result.current, "project")).toHaveLength(0);
  });

  // A renamed project keeps its original slug, so the slug is often the only
  // thing that still matches what the URL showed; the id is what a support
  // thread quotes.
  it("is findable by name, slug and id", () => {
    mocks.organizations = [acme([project("Payments", "billing-a1b2")])];
    const { result } = renderCandidates();
    const [payments] = byKind(result.current, "project");

    expect(payments?.title).toBe("Payments");
    expect(payments?.detail).toBe("Project · billing-a1b2");
    expect(payments?.keywords).toEqual(
      expect.arrayContaining([
        "Payments",
        "billing-a1b2",
        "project-billing-a1b2",
      ]),
    );
  });

  // "Default" / "default" is the same name, so the slug would only repeat
  // the label.
  it("omits the slug from the detail when it only repeats the name", () => {
    mocks.organizations = [acme([project("Default", "default")])];
    const { result } = renderCandidates();
    expect(byKind(result.current, "project")[0]?.detail).toBe("Project");
  });

  it("opens the project and drops the cache when switching projects", () => {
    mocks.organizations = [acme([project("Billing", "billing")])];
    const { result } = renderCandidates();

    void byKind(result.current, "project")[0]?.run("open");

    expect(mocks.navigate).toHaveBeenCalledWith("/acme/projects/billing");
    expect(mocks.clearQueryCache).toHaveBeenCalled();
  });

  // Selecting the project you are already in is a jump to its overview, not
  // a switch — dropping the cache there would refetch the whole page for
  // nothing.
  it("keeps the cache when opening the project already in the URL", () => {
    mocks.organizations = [acme([project("Default", "default")])];
    const { result } = renderCandidates();

    void byKind(result.current, "project")[0]?.run("open");

    expect(mocks.navigate).toHaveBeenCalledWith("/acme/projects/default");
    expect(mocks.clearQueryCache).not.toHaveBeenCalled();
  });

  // The hook's whole reason to exist: at the org level there is no project
  // slug in the path, and without an org slug either the organization has
  // to come from the session.
  it("falls back to the active organization when the path carries no org slug", () => {
    mocks.inProject = false;
    mocks.orgSlug = undefined;
    mocks.activeOrganizationId = "org-other";
    mocks.organizations = [
      acme([project("Widgets", "widgets")]),
      {
        id: "org-other",
        slug: "other",
        name: "Other",
        projects: [project("Ledger", "ledger")],
      },
    ];
    const { result } = renderCandidates({
      orgSlug: undefined,
      projectSlug: undefined,
    });
    const projects = byKind(result.current, "project");

    expect(projects.map((c) => c.title)).toEqual(["Ledger"]);
    void projects[0]?.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith("/other/projects/ledger");
  });

  it("is offered outside a project too", () => {
    mocks.inProject = false;
    mocks.organizations = [acme([project("Widgets", "widgets")])];
    const { result } = renderCandidates();
    expect(byKind(result.current, "project")).toHaveLength(1);
  });
});

describe("useActionCandidates", () => {
  it("maps the action group to the detail string", () => {
    const onSelect = vi.fn();
    mocks.actions = [
      {
        id: "nav-org-settings",
        label: "Settings",
        group: "Organization",
        onSelect,
      },
      {
        id: "nav-page-mcp",
        label: "MCP",
        group: "Pages",
        onSelect,
        stage: "beta",
      },
      { id: "tool-1", label: "Run tool", group: "Tool Actions", onSelect },
    ];
    const { result } = renderCandidates();
    const pages = byKind(result.current, "page");

    expect(pages.map((p) => p.detail)).toEqual([
      "Organization page",
      "Page",
      "Tool action",
    ]);
    expect(pages[0]?.id).toBe("action:nav-org-settings");
    expect(pages[1]?.stage).toBe("beta");

    void pages[0]?.run("open");
    expect(onSelect).toHaveBeenCalledTimes(1);
  });
});

describe("useRecentCandidates", () => {
  it("does not offer stored Channels visits while Channels is hidden", () => {
    mocks.recents = [
      {
        label: "Private agent session",
        href: "/acme/projects/default/channels?thread=private-id",
        visitedAt: 1,
      },
    ];
    expect(byKind(renderCandidates().result.current, "recent")).toHaveLength(0);

    mocks.flags = ["channels"];
    expect(
      byKind(renderCandidates().result.current, "recent").map((c) => c.title),
    ).toEqual(["Private agent session"]);
  });

  it("does not offer stored Chat or Assistants visits on a deployment without assistants", () => {
    mocks.assistantsAvailable = false;
    mocks.recents = [
      { label: "Chat", href: "/acme/projects/default/chat", visitedAt: 1 },
      {
        label: "Support assistant",
        href: "/acme/projects/default/assistants/assistant-a",
        visitedAt: 2,
      },
      { label: "Slack", href: "/acme/mcp/slack", visitedAt: 3 },
    ];
    const { result } = renderCandidates();
    expect(byKind(result.current, "recent").map((c) => c.title)).toEqual([
      "Slack",
    ]);
  });

  // The stored entries are keyed per user, and until the session resolves
  // whatever the hook last read belongs to somebody else's key.
  it("yields nothing, and does not read, until the user id has resolved", () => {
    mocks.recents = [{ label: "Slack", href: "/acme/mcp/slack", visitedAt: 1 }];
    const { result } = renderCandidates({ recentsUserId: null });

    expect(byKind(result.current, "recent")).toHaveLength(0);
    expect(mocks.recentsArgs.length).toBeGreaterThan(0);
    for (const args of mocks.recentsArgs) {
      expect(args).toEqual([undefined, "acme", "default", false]);
    }
  });

  it("reads under the resolved user id only while the palette is open", () => {
    renderCandidates({ enabled: false });
    for (const args of mocks.recentsArgs) {
      expect(args).toEqual(["user_1", "acme", "default", false]);
    }

    mocks.recentsArgs = [];
    renderCandidates();
    expect(mocks.recentsArgs.at(-1)).toEqual([
      "user_1",
      "acme",
      "default",
      true,
    ]);
  });

  it("adapts recents into open-only candidates that navigate", () => {
    mocks.recents = [
      {
        label: "Slack",
        href: "/acme/projects/default/mcp/slack",
        icon: "network",
        visitedAt: 1,
      },
    ];
    const { result } = renderCandidates();
    const [recent] = byKind(result.current, "recent");

    expect(recent?.id).toBe("recent:/acme/projects/default/mcp/slack");
    expect(recent?.detail).toBe("Recently visited");
    expect(recent?.verbs).toEqual(["open"]);
    void recent?.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/default/mcp/slack",
    );
  });

  it("uses the person's display name for an identity-page recent", () => {
    mocks.recents = [
      {
        label: "ada@example.test",
        href: "/acme/projects/default/identities/dXNlcjptMQ/overview",
        icon: "user",
        visitedAt: 2,
      },
      {
        label: "Identities",
        href: "/acme/projects/default/identities",
        icon: "users",
        visitedAt: 1,
      },
    ];
    const { result } = renderCandidates();
    const [person] = byKind(result.current, "recent");

    expect(person?.title).toBe("ada@example.test");
  });
});

describe("useSourceCandidates", () => {
  beforeEach(() => {
    // Sources are a tab of the MCP section, behind its reader gate.
    mocks.scopes = ["mcp:read"];
    mocks.deployment = {
      openapiv3Assets: [
        { id: "doc-1", name: "Petstore", slug: "petstore", assetId: "a-1" },
      ],
      functionsAssets: [
        { id: "fn-1", name: "Billing", slug: "billing", assetId: "a-2" },
      ],
    };
  });

  // The Sources page addresses a document or function by its deployment asset
  // id; the palette must open the same page rather than the MCP index.
  it("opens an OpenAPI document or function on its own source page", () => {
    const { result } = renderCandidates();
    const [petstore, billing] = byKind(result.current, "source");

    expect(petstore?.detail).toBe("Source · OpenAPI");
    expect(petstore?.keywords).toEqual(
      expect.arrayContaining(["petstore", "openapi", "doc-1"]),
    );
    void petstore?.run("open");
    expect(mocks.navigate).toHaveBeenLastCalledWith(
      "/acme/projects/default/mcp/sources/doc-1",
    );

    expect(billing?.detail).toBe("Source · function");
    void billing?.run("open");
    expect(mocks.navigate).toHaveBeenLastCalledWith(
      "/acme/projects/default/mcp/sources/fn-1",
    );
  });
});

describe("usePolicyCandidates", () => {
  const policies = [
    {
      id: "p-1",
      name: "Block secrets",
      enabled: true,
      sources: ["gitleaks"],
      action: "block",
      policyType: "standard",
    },
    {
      id: "p-2",
      name: "No customer data",
      enabled: true,
      sources: [],
      action: "flag",
      policyType: "prompt_based",
    },
    // The policy behind the Shadow MCP page's "blocked by default" setting.
    // Guardrails does not list it, so the palette does not either.
    {
      id: "p-3",
      name: "Shadow MCP",
      enabled: true,
      sources: ["shadow_mcp"],
      action: "block",
      policyType: "standard",
      shadowMcpDisposition: "block_all",
    },
  ];

  it("lists standard and prompt-based policies", () => {
    mocks.scopes = ["org:admin"];
    mocks.policies = policies;
    const { result } = renderCandidates();

    const [standard, promptBased] = byKind(result.current, "policy");
    expect([standard?.title, promptBased?.title]).toEqual([
      "Block secrets",
      "No customer data",
    ]);
    expect(standard?.keywords).not.toContain("prompt-based");
    expect(promptBased?.keywords).toEqual(
      expect.arrayContaining(["prompt", "prompt-based"]),
    );
  });
});

describe("useRuleCandidates", () => {
  // The rules page resolves `?rule=` by the stable `custom.*` rule id; the
  // row's database uuid opens nothing there.
  it("addresses a custom rule by its custom.* rule id, not its database id", () => {
    mocks.scopes = ["org:admin"];
    mocks.rules = [
      {
        id: "0f0e0d0c-0000-4000-8000-000000000001",
        ruleId: "custom.pii-ssn",
        title: "SSN in prompt",
        severity: "high",
      },
    ];
    const { result } = renderCandidates();
    const [custom] = byKind(result.current, "rule").filter(
      (c) => c.title === "SSN in prompt",
    );

    expect(custom?.id).toBe("rule:custom.pii-ssn");
    expect(custom?.keywords).toContain("custom.pii-ssn");
    expect(custom?.keywords).not.toContain(
      "0f0e0d0c-0000-4000-8000-000000000001",
    );
    void custom?.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/default/risk-policies?tab=detection-rules&rule=custom.pii-ssn",
    );
  });
});

describe("useLauncherCandidates", () => {
  it.each([
    {
      orgSlug: "acme-demo",
      scopes: ["org:demo_admin_read", "project:read"],
      expected: true,
    },
    { orgSlug: "acme", scopes: ["org:read", "project:read"], expected: false },
    {
      orgSlug: "acme",
      scopes: ["org:demo_admin_read", "project:read"],
      expected: false,
    },
    {
      orgSlug: "acme-demo",
      scopes: ["org:read", "project:read"],
      expected: false,
    },
  ])(
    "gates detection search and inclusion with the organization read check (%o)",
    ({ orgSlug, scopes, expected }) => {
      mocks.orgSlug = orgSlug;
      mocks.scopes = scopes;
      const { result } = renderCandidates({ enabled: true, query: "Agent" });
      expect(mocks.aiDetectionOptions.at(-1)).toEqual({
        enabled: expected,
        query: "Agent",
      });
      expect(
        result.current.some((candidate) => candidate.kind === "ai_detection"),
      ).toBe(expected);
      expect(mocks.readChecks.at(-1)).toMatchObject({
        scope: orgSlug === "acme-demo" ? "org:demo_admin_read" : "org:admin",
        resourceId: "org-acme",
      });
      // Read-only demo access must not open unrelated admin surfaces.
      expect(mocks.shadowMCPServerOptions.at(-1)).toEqual({ enabled: false });
    },
  );

  // The Shadow MCP page's own gate: org admins, inside a project, palette
  // open, and a query long enough to load remote inventories.
  it.each([
    {
      scopes: ["org:admin", "project:read"],
      enabled: true,
      query: "resource",
      expected: true,
    },
    {
      scopes: ["org:read", "project:read"],
      enabled: true,
      query: "resource",
      expected: false,
    },
    {
      scopes: ["org:admin", "project:read"],
      enabled: false,
      query: "resource",
      expected: false,
    },
    {
      scopes: ["org:admin", "project:read"],
      enabled: true,
      query: "r",
      expected: false,
    },
  ])(
    "gates detected tools independently from other remote inventories (%o)",
    ({ scopes, enabled, query, expected }) => {
      mocks.scopes = scopes;
      const { result } = renderCandidates({ enabled, query });

      const aiExpected =
        enabled && scopes.includes("org:admin") && query.trim().length >= 1;
      expect(mocks.aiDetectionOptions.at(-1)).toEqual({
        enabled: aiExpected,
        query,
      });
      expect(result.current.some((c) => c.kind === "ai_detection")).toBe(
        aiExpected,
      );
      expect(mocks.shadowMCPServerOptions.at(-1)).toEqual({
        enabled: expected,
      });
      expect(result.current.some((c) => c.kind === "shadow_mcp_server")).toBe(
        expected,
      );
    },
  );

  it("registers gateway discovery with the palette open state", () => {
    renderCandidates({ enabled: false });
    expect(mocks.gatewayCandidateOptions.at(-1)).toMatchObject({
      enabled: false,
    });
  });
  it("orders sources: actions, recents, marketplace, mcp servers, gateways, catalog, …, people", () => {
    mocks.scopes = ["org:read", "org:admin", "mcp:write", "project:read"];
    mocks.actions = [
      { id: "a", label: "A", group: "Pages", onSelect: vi.fn() },
    ];
    mocks.recents = [{ label: "R", href: "/r", visitedAt: 1 }];
    mocks.publishStatus = { configured: true, connected: true, upToDate: true };
    mocks.mcpServers = [mcpServer("Slack", "slack-a1", "private")];
    mocks.gateways = [{ id: "gateway-1", name: "Support Gateway" }];
    mocks.catalogServers = [catalogServer("Datadog", "com.datadoghq/datadog")];
    mocks.members = [
      {
        id: "m1",
        name: "Ada",
        email: "a@x",
        roleIds: [],
        directoryRoleIds: [],
      },
    ];
    mocks.organizations = [acme([project("Widgets", "widgets")])];
    const { result } = renderCandidates();

    // Built-in detection rules are static, so an admin always has `rule` rows.
    expect([...new Set(result.current.map((c) => c.kind))]).toEqual([
      "page",
      "recent",
      "marketplace",
      "mcp_server",
      "gateway",
      "catalog",
      "mcp_sign_in",
      "rule",
      "shadow_mcp_server",
      "ai_detection",
      "project",
    ]);
  });

  it("changes the search access key for row grants with identical coarse gates", () => {
    mocks.scopes = ["assistant:read"];
    mocks.grants = [
      { scope: "assistant:read", selectors: [{ resourceId: "assistant-a" }] },
    ];
    const hook = renderCandidates();
    const firstKey = mocks.indexOptions.at(-1)?.accessKey;

    mocks.grants = [
      { scope: "assistant:read", selectors: [{ resourceId: "assistant-b" }] },
    ];
    hook.rerender();
    const secondKey = mocks.indexOptions.at(-1)?.accessKey;

    expect(secondKey).not.toBe(firstKey);
    expect(mocks.indexOptions.at(-1)?.enabled).toBe(true);
  });

  it("suppresses successful legacy inventories except specialized MCP rows", () => {
    mocks.indexFallback = false;
    mocks.scopes = ["assistant:read", "skill:read", "mcp:read"];
    renderCandidates();

    for (const name of ["useAssistantsList", "useSkillsInfinite"]) {
      expect(optionsOf(mocks.calls[name]?.at(-1)).enabled, name).toBe(false);
    }
    expect(optionsOf(mocks.calls.useMcpServers?.at(-1)).enabled).toBe(true);
  });

  it("keeps remote inventories disabled for an ineligible short query", () => {
    mocks.indexFallback = false;
    mocks.scopes = ["assistant:read", "skill:read"];
    renderCandidates({ query: "😀" });

    expect(mocks.indexOptions.at(-1)).toMatchObject({
      enabled: true,
      query: "😀",
    });
    expect(optionsOf(mocks.calls.useAssistantsList?.at(-1)).enabled).toBe(
      false,
    );
    expect(optionsOf(mocks.calls.useSkillsInfinite?.at(-1)).enabled).toBe(
      false,
    );
    expect(optionsOf(mocks.calls.useMcpServers?.at(-1)).enabled).toBe(false);
    expect(optionsOf(mocks.calls.useSessionInfo?.at(-1)).enabled).toBe(false);
  });

  it("enables legacy inventory only for each failed remote kind", () => {
    mocks.indexFallback = false;
    mocks.failedKinds = ["assistant", "plugin"];
    mocks.scopes = [
      "org:read",
      "org:admin",
      "mcp:read",
      "project:read",
      "assistant:read",
      "skill:read",
    ];
    renderCandidates();

    expect(optionsOf(mocks.calls.usePlugins?.at(-1)).enabled).toBe(true);
    for (const name of [
      "useMetaMcpServers",
      "useListEnvironments",
      "useRiskListCustomDetectionRules",
    ]) {
      expect(optionsOf(mocks.calls[name]?.at(-1)).enabled, name).toBe(false);
    }
    expect(optionsOf(mocks.calls.useAssistantsList?.at(-1)).enabled).toBe(true);
    expect(optionsOf(mocks.calls.useSkillsInfinite?.at(-1)).enabled).toBe(
      false,
    );
    expect(optionsOf(mocks.calls.useMcpServers?.at(-1)).enabled).toBe(true);
  });

  it("offers no assistants on a deployment without assistants", () => {
    mocks.assistantsAvailable = false;
    mocks.indexFallback = false;
    mocks.failedKinds = ["assistant"];
    mocks.scopes = ["assistant:read"];
    mocks.indexCandidates = [
      {
        id: "assistant:assistant-a",
        kind: "assistant",
        title: "Support Assistant",
        group: "Assistants",
        run: vi.fn(),
      },
    ];
    const { result } = renderCandidates();

    expect(optionsOf(mocks.calls.useAssistantsList?.at(-1)).enabled).toBe(
      false,
    );
    expect(byKind(result.current, "assistant")).toHaveLength(0);
  });

  it("deduplicates remote MCP open rows in favor of specialized local rows", () => {
    mocks.indexFallback = false;
    mocks.scopes = ["mcp:read", "mcp:write"];
    mocks.mcpServers = [mcpServer("Local server", "local", "private")];
    mocks.indexCandidates = [
      {
        id: "mcp:toolset-local",
        kind: "mcp_server",
        title: "Remote server",
        detail: "MCP server",
        keywords: ["mcp", "server-local"],
        resourceIdentity: {
          id: "toolset-local",
          routeSelector: "server-local",
        },
        verbs: ["open"],
        group: "MCP Servers",
        run: vi.fn(),
      },
    ];

    const { result } = renderCandidates();
    const candidates = result.current.filter(
      (candidate) => candidate.id === "mcp:server-local",
    );

    expect(candidates).toHaveLength(1);
    expect(
      result.current.some((candidate) => candidate.id === "mcp:toolset-local"),
    ).toBe(false);
    expect(candidates[0]).toMatchObject({
      title: "Local server",
      detail: "MCP server · enabled",
      verbs: ["open", "disable"],
    });
  });

  it("does not deduplicate a UUID-shaped MCP alias that collides with a local ID", () => {
    mocks.indexFallback = false;
    mocks.scopes = ["mcp:read"];
    mocks.mcpServers = [
      {
        ...mcpServer("Local server", "local", "private"),
        id: "11111111-1111-4111-8111-111111111111",
      },
    ];
    mocks.indexCandidates = [
      {
        id: "mcp:different-server",
        kind: "mcp_server",
        title: "Distinct remote server",
        detail: "MCP server",
        keywords: ["mcp", "11111111-1111-4111-8111-111111111111"],
        resourceIdentity: {
          id: "different-server",
          routeSelector: "different-route",
        },
        verbs: ["open"],
        group: "MCP Servers",
        run: vi.fn(),
      },
    ];

    const { result } = renderCandidates();

    expect(
      byKind(result.current, "mcp_server").map((candidate) => candidate.id),
    ).toEqual([
      "mcp:11111111-1111-4111-8111-111111111111",
      "mcp:different-server",
    ]);
  });

  it("uses remote search for all seven migrated kinds", () => {
    mocks.indexFallback = false;
    mocks.indexCandidates = [
      {
        id: "environment:later",
        kind: "environment",
        title: "Later environment",
        detail: "Environment",
        keywords: ["environment", "later"],
        verbs: ["open"],
        group: "Skills",
        run: vi.fn(),
      },
    ];
    mocks.scopes = [
      "org:read",
      "org:admin",
      "mcp:read",
      "project:read",
      "assistant:read",
      "skill:read",
    ];

    const { result } = renderCandidates();

    expect(mocks.indexOptions).toHaveLength(1);
    expect(mocks.indexOptions[0]?.enabled).toBe(true);
    expect(
      result.current.some((candidate) => candidate.id === "environment:later"),
    ).toBe(true);
    for (const name of [
      "useMetaMcpServers",
      "usePlugins",
      "useListEnvironments",
      "useRiskListCustomDetectionRules",
    ]) {
      const calls = mocks.calls[name] ?? [];
      expect(calls.length, name).toBeGreaterThan(0);
      for (const args of calls)
        expect(optionsOf(args).enabled, name).toBe(false);
    }
    for (const name of ["useMcpServers", "useListDeployments"]) {
      for (const args of mocks.calls[name] ?? []) {
        expect(optionsOf(args).enabled, name).toBe(true);
      }
    }
    for (const name of ["useAssistantsList", "useSkillsInfinite"]) {
      for (const args of mocks.calls[name] ?? []) {
        expect(optionsOf(args).enabled, name).toBe(false);
      }
    }
  });

  it("passes enabled:false to every SDK query while the palette is closed", () => {
    mocks.scopes = ["org:read", "org:admin", "project:read"];
    renderCandidates({ enabled: false });

    const names = Object.keys(mocks.calls);
    expect(names).toEqual(
      expect.arrayContaining([
        "useMcpServers",
        "useMetaMcpServers",
        "useListMCPCatalog",
        "usePublishStatus",
        "usePlugins",
        "useAssistantsList",
        "useListEnvironments",
        "useLatestDeployment",
        "useListDeployments",
        "useRiskListPolicies",
        "useRiskListCustomDetectionRules",
        "useListMcpApprovalRequests",
        "useMembers",
        "useSessionInfo",
      ]),
    );
    for (const name of names) {
      for (const args of mocks.calls[name] ?? []) {
        const options = (args as unknown[])[2] as { enabled?: boolean };
        expect(options?.enabled, name).toBe(false);
      }
    }
  });

  // The dashboard's query defaults throw non-401/403 errors to the nearest
  // error boundary, and the palette has none: every source must opt out so a
  // failing endpoint degrades to no candidates instead of a blank palette.
  it("never lets an SDK query throw to an error boundary", () => {
    mocks.scopes = ["org:read", "org:admin", "mcp:read", "project:read"];
    renderCandidates();

    const names = Object.keys(mocks.calls);
    expect(names.length).toBeGreaterThan(0);
    for (const name of names) {
      for (const args of mocks.calls[name] ?? []) {
        expect(optionsOf(args).throwOnError, name).toBe(false);
      }
    }
  });

  // The SDK folds gramProject into the query key; without it one cache entry
  // would serve every project and a switch would show the last one's rows.
  it("keys every project-scoped query by the current project", () => {
    mocks.scopes = ["org:read", "org:admin", "mcp:read", "project:read"];
    renderCandidates();

    for (const name of [
      "useMcpServers",
      "useMetaMcpServers",
      "useListMCPCatalog",
      "usePublishStatus",
      "usePlugins",
      "useAssistantsList",
      "useListEnvironments",
      "useLatestDeployment",
      "useListDeployments",
      "useRiskListPolicies",
      "useRiskListCustomDetectionRules",
      "useListMcpApprovalRequests",
    ]) {
      expect(mocks.calls[name], name).toBeDefined();
      for (const args of mocks.calls[name] ?? []) {
        expect(requestOf(args)?.gramProject, name).toBe("default");
      }
    }
  });

  // The Plugins page opens for org readers and for whoever can edit plugins
  // (usePluginWriteAccess); a member with neither never fires its list call
  // from the palette.
  it("does not fetch plugins without a scope that reaches the Plugins page", () => {
    mocks.scopes = ["mcp:read", "project:read", "project:write"];
    renderCandidates();
    expect(mocks.calls["usePlugins"]?.length).toBeGreaterThan(0);
    for (const args of mocks.calls["usePlugins"] ?? []) {
      expect(optionsOf(args).enabled).toBe(false);
    }

    mocks.calls = {};
    mocks.scopes = ["org:read"];
    renderCandidates();
    expect(mocks.calls["usePlugins"]?.length).toBeGreaterThan(0);
    for (const args of mocks.calls["usePlugins"] ?? []) {
      expect(optionsOf(args).enabled).toBe(true);
    }
  });

  // plugin:write on the project is enough to edit plugins, so it is enough
  // to list them — without any org scope.
  it("fetches plugins for a plugin writer without org:read", () => {
    mocks.pluginWriteAccess = true;
    renderCandidates();
    expect(mocks.calls["usePlugins"]?.length).toBeGreaterThan(0);
    for (const args of mocks.calls["usePlugins"] ?? []) {
      expect(optionsOf(args).enabled).toBe(true);
    }
  });

  // Without a resource id hasScope is existential, so an admin of some other
  // organization would pass and fire this tenant's forbidden calls.
  it("names the organization on every org-scoped check and the project on the catalog check", () => {
    mocks.scopes = ["org:read", "org:admin", "project:read"];
    renderCandidates();

    const against = (fn: "hasAnyScope" | "hasScope", scopes: string[]) =>
      mocks.rbacCalls
        .filter(
          (call) => call.fn === fn && call.scopes.join() === scopes.join(),
        )
        .map((call) => call.resourceId);
    expect(against("hasAnyScope", ["org:admin"])).toEqual(["org-acme"]);
    expect(against("hasScope", ["org:admin"])).toContain("org-acme");
    // People and plugins both gate on org readership.
    expect(against("hasAnyScope", ["org:read", "org:admin"])).toEqual([
      "org-acme",
      "org-acme",
    ]);
    expect(against("hasScope", ["project:read"])).toEqual(["project-default"]);
  });

  it("does not fetch admin-only groups for non-admins even when open", () => {
    renderCandidates();

    for (const name of [
      "useRiskListPolicies",
      "useRiskListCustomDetectionRules",
      "useListMcpApprovalRequests",
      "useMembers",
    ]) {
      for (const args of mocks.calls[name] ?? []) {
        const options = (args as unknown[])[2] as { enabled?: boolean };
        expect(options?.enabled, name).toBe(false);
      }
    }
  });
});

describe("new resource source wiring", () => {
  beforeEach(() => {
    mocks.includeNewResourceFixtures = true;
  });
  it("offers the platform setups, gated on the project", () => {
    const { result } = renderCandidates();
    expect(
      result.current.some((c) => c.id === "platform-setup:github-actions"),
    ).toBe(true);
    expect(usePlatformSetupCandidates).toHaveBeenLastCalledWith({
      enabled: true,
      inProject: true,
    });
  });

  it("offers no platform setup from the organization shell", () => {
    const { result } = renderCandidates({ inProject: false });
    expect(
      result.current.some((c) => c.id === "platform-setup:github-actions"),
    ).toBe(false);
    expect(usePlatformSetupCandidates).toHaveBeenLastCalledWith({
      enabled: true,
      inProject: false,
    });
  });
  it("includes skills only with project skill:read access", () => {
    mocks.scopes = ["skill:read"];
    const { result } = renderCandidates();
    expect(result.current.some((c) => c.id === "skill:test")).toBe(true);
    expect(result.current.some((c) => c.id === "agent-identity:test")).toBe(
      false,
    );
    expect(useSkillCandidates).toHaveBeenLastCalledWith({ enabled: true });
    expect(mocks.rbacCalls).toContainEqual({
      fn: "hasScope",
      scopes: ["skill:read"],
      resourceId: "project-default",
    });
  });

  it.each([false, true])(
    "includes devices with organization read access (in a project: %s)",
    (inProject) => {
      mocks.scopes = ["org:read"];
      const { result } = renderCandidates({ inProject });
      expect(result.current.some((c) => c.id === "managed-device:test")).toBe(
        true,
      );
      expect(useManagedDeviceCandidates).toHaveBeenLastCalledWith({
        enabled: true,
      });
      expect(mocks.rbacCalls).toContainEqual({
        fn: "hasAnyScope",
        scopes: ["org:read", "org:admin"],
        resourceId: "org-acme",
      });
    },
  );

  it("includes device profiles for organization admins only", () => {
    mocks.scopes = ["org:read"];
    const reader = renderCandidates({ inProject: false });
    expect(
      reader.result.current.some((c) => c.id === "device-profile:test"),
    ).toBe(false);
    expect(useDeviceProfileCandidates).toHaveBeenLastCalledWith({
      enabled: false,
    });
    reader.unmount();

    mocks.scopes = ["org:admin"];
    const admin = renderCandidates({ inProject: false });
    expect(
      admin.result.current.some((c) => c.id === "device-profile:test"),
    ).toBe(true);
    expect(useDeviceProfileCandidates).toHaveBeenLastCalledWith({
      enabled: true,
    });
  });

  it("includes data encryption keys for organization readers only", () => {
    const outsider = renderCandidates({ inProject: false });
    expect(
      outsider.result.current.some((c) => c.id === "data-encryption-key:test"),
    ).toBe(false);
    expect(useDataEncryptionKeyCandidates).toHaveBeenLastCalledWith({
      enabled: false,
    });
    outsider.unmount();

    mocks.scopes = ["org:read"];
    const reader = renderCandidates({ inProject: false });
    expect(
      reader.result.current.some((c) => c.id === "data-encryption-key:test"),
    ).toBe(true);
    expect(useDataEncryptionKeyCandidates).toHaveBeenLastCalledWith({
      enabled: true,
    });
  });

  it("does not request devices without organization read access", () => {
    const { result } = renderCandidates();
    expect(result.current.some((c) => c.id === "managed-device:test")).toBe(
      false,
    );
    expect(useManagedDeviceCandidates).toHaveBeenLastCalledWith({
      enabled: false,
    });
  });

  it("does not request skills without read access", () => {
    const { result } = renderCandidates();
    expect(result.current.some((c) => c.id === "skill:test")).toBe(false);
    expect(useSkillCandidates).toHaveBeenLastCalledWith({ enabled: false });
  });

  it("does not request project skills from the organization shell", () => {
    mocks.scopes = ["skill:read"];
    const { result } = renderCandidates({ inProject: false });
    expect(result.current.some((c) => c.id === "skill:test")).toBe(false);
    expect(useSkillCandidates).toHaveBeenLastCalledWith({ enabled: false });
    expect(result.current.some((c) => c.id === "agent-identity:test")).toBe(
      true,
    );
    expect(useAgentIdentityCandidates).toHaveBeenLastCalledWith({
      enabled: true,
    });
  });

  it("disables the new sources while the palette is closed", () => {
    mocks.scopes = ["skill:read", "org:read"];
    renderCandidates({ enabled: false });
    expect(useSkillCandidates).toHaveBeenLastCalledWith({ enabled: false });
    expect(useAgentIdentityCandidates).toHaveBeenLastCalledWith({
      enabled: false,
    });
    expect(useManagedDeviceCandidates).toHaveBeenLastCalledWith({
      enabled: false,
    });
  });
});
