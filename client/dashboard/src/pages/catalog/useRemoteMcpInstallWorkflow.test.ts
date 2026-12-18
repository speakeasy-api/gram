import { waitForHookState as waitFor } from "@/test/waitForHookState";
import { accountSpecifiers, accountSetupUrls } from "./account-provider";
import { bambooHRRemoteTemplate } from "./provider-setup/bamboohr";
import { oktaRemoteTemplate } from "./provider-setup/okta";
import { snowflakeRemoteTemplate } from "./snowflake-install";
import { act, renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const session = { organizationOverride: false };

const mockCreatePolicy = vi.fn();
const mockCreateServer = vi.fn();
const mockDeleteServer = vi.fn();
const mockCreateServerHeader = vi.fn();
const mockProbeURL = vi.fn();
const mockDiscoverProtectedResourceMetadata = vi.fn();
const mockMcpServersCreate = vi.fn();
const mockMcpServersUpdate = vi.fn();
const mockFetchIssuerMetadata = vi.fn();
const mockGetIssuer = vi.fn();
const mockCommitIdentity = vi.fn();
const mockMcpEndpointsCreate = vi.fn();
const mockAuthedFetch = vi.fn();
const mockUnproxiedCreateServer = vi.fn();
const mockUnproxiedDeleteServer = vi.fn();
const mockFetchImageFromURL = vi.fn();
const mockMcpMetadataSet = vi.fn();
const mockSetShadowMCPOfficialServer = vi.fn();

// Return a stable client reference to avoid re-render loops from useCallback deps
const mockClient = {
  risk: { policies: { create: mockCreatePolicy } },
  access: { setShadowMCPOfficialServer: mockSetShadowMCPOfficialServer },
  remoteMcp: {
    createServer: mockCreateServer,
    deleteServer: mockDeleteServer,
    createServerHeader: mockCreateServerHeader,
    probeURL: mockProbeURL,
    discoverProtectedResourceMetadata: mockDiscoverProtectedResourceMetadata,
  },
  mcpServers: {
    create: mockMcpServersCreate,
    update: mockMcpServersUpdate,
  },
  remoteSessionIssuers: {
    fetchMetadata: mockFetchIssuerMetadata,
    get: mockGetIssuer,
  },
  remoteSessions: {
    commitServerIdentityConfiguration: mockCommitIdentity,
  },
  mcpEndpoints: {
    create: mockMcpEndpointsCreate,
  },
  unproxiedMcp: {
    createServer: mockUnproxiedCreateServer,
    deleteServer: mockUnproxiedDeleteServer,
  },
  assets: {
    fetchImageFromURL: mockFetchImageFromURL,
  },
  mcpMetadata: {
    set: mockMcpMetadataSet,
  },
};

vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => mockClient,
  useSlugs: () => ({ orgSlug: "test-org", projectSlug: "test-project" }),
  useProjectSlugForRequests: () => "test-project",
}));

vi.mock("@/contexts/Auth", () => ({
  useIsPlatformAdmin: () => false,
  useSession: () => session,
}));

vi.mock("@/contexts/Fetcher", () => ({
  useFetcher: () => ({ fetch: mockAuthedFetch }),
}));

vi.mock("sonner", () => ({
  toast: { warning: vi.fn(), success: vi.fn(), error: vi.fn() },
}));

vi.mock("@gram/client/react-query/remoteMcpServers.js", () => ({
  useRemoteMcpServers: vi.fn(() => ({ data: undefined })),
  invalidateAllRemoteMcpServers: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/unproxiedMcpServers.js", () => ({
  useUnproxiedMcpServers: vi.fn(() => ({ data: undefined })),
  invalidateAllUnproxiedMcpServers: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/remoteMcpServerHeaders.js", () => ({
  invalidateAllRemoteMcpServerHeaders: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/mcpServers.js", () => ({
  useMcpServers: vi.fn(() => ({ data: undefined })),
  invalidateAllMcpServers: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/latestDeployment.js", () => ({
  useLatestDeployment: vi.fn(() => ({ data: undefined })),
}));
vi.mock("@gram/client/react-query/grants.js", () => ({
  invalidateAllGrants: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/mcpEndpoints.js", () => ({
  invalidateAllMcpEndpoints: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/getMcpMetadata.js", () => ({
  invalidateAllGetMcpMetadata: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/userSessionIssuers.js", () => ({
  invalidateAllUserSessionIssuers: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/remoteSessionIssuers.js", () => ({
  invalidateAllRemoteSessionIssuers: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/remoteSessionClients.js", () => ({
  invalidateAllRemoteSessionClients: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/riskListPolicies.js", () => ({
  invalidateAllRiskListPolicies: vi.fn(() => Promise.resolve()),
}));

vi.mock("@gram/client/react-query/shadowMCPInventory.js", () => ({
  invalidateAllShadowMCPInventory: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/shadowMCPInventoryServer.js", () => ({
  invalidateAllShadowMCPInventoryServer: vi.fn(() => Promise.resolve()),
}));
vi.mock("@gram/client/react-query/findShadowMCPInventoryServers.js", () => ({
  invalidateAllFindShadowMCPInventoryServers: vi.fn(() => Promise.resolve()),
}));

vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({}),
}));

import type { ExternalMCPRemote } from "@gram/client/models/components/externalmcpremote.js";
import { useMcpServers } from "@gram/client/react-query/mcpServers.js";
import { useRemoteMcpServers } from "@gram/client/react-query/remoteMcpServers.js";
import type { CatalogServer } from "@/pages/catalog/hooks";
import {
  headerValueKey,
  useRemoteMcpInstallWorkflow,
} from "./useRemoteMcpInstallWorkflow";

const mockUseRemoteMcpServers = vi.mocked(useRemoteMcpServers);
const mockUseMcpServers = vi.mocked(useMcpServers);

function remote(url: string, headerNames: string[] = []): ExternalMCPRemote {
  return {
    url,
    transportType: "streamable-http",
    headers: headerNames.length
      ? headerNames.map((name) => ({ name, isSecret: true, isRequired: true }))
      : undefined,
  };
}

function makeServer(overrides: Partial<CatalogServer> = {}): CatalogServer {
  return {
    description: "A test server",
    registryId: "reg-1",
    registrySpecifier: "test/server",
    version: "1.0.0",
    meta: {},
    toolCount: 0,
    isReadOnly: false,
    supportsDcr: false,
    remotes: [remote("https://mcp.example.com/mcp")],
    ...overrides,
  } as CatalogServer;
}

// IMPORTANT: The hook re-partitions on server-array identity changes, so the
// servers array must be a stable reference across renders. Inline `[]`
// literals in the renderHook callback create a new array each render →
// infinite loop → OOM.
const EMPTY_SERVERS: CatalogServer[] = [];

// The Shadow MCP server people reach directly at the catalog endpoint. Kept
// stable for the same reason as the servers array.
const SHADOW_REPLACEMENTS = [
  {
    projectId: "proj-1",
    remoteUrl: "https://mcp.example.com/mcp",
    shadowServerUrl: "https://mcp.example.com/mcp/",
    shadowName: "Example",
    shadowServerSlug: "mcp-example-com-mcp-12345678",
    userCount: 3,
  },
];
const NO_SHADOW_REPLACEMENTS: typeof SHADOW_REPLACEMENTS = [];
// Two endpoint spellings of one upstream match one Shadow MCP server.
const DUPLICATE_SHADOW_REPLACEMENTS = [
  SHADOW_REPLACEMENTS[0]!,
  { ...SHADOW_REPLACEMENTS[0]!, remoteUrl: "https://mcp.example.com/mcp/" },
];

describe("useRemoteMcpInstallWorkflow", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    session.organizationOverride = false;
    mockUseRemoteMcpServers.mockReturnValue({
      data: undefined,
    } as ReturnType<typeof useRemoteMcpServers>);
    mockCreateServer.mockImplementation((request) =>
      Promise.resolve({
        id: "rms-1",
        slug: "rms-slug",
        url: request.createServerForm.url,
        name: request.createServerForm.name,
        transportType: "streamable-http",
      }),
    );
    mockMcpServersCreate.mockResolvedValue({
      id: "mcp-server-1",
      slug: "mcp-server-slug",
      projectId: "proj-1",
      remoteMcpServerId: "rms-1",
      userSessionIssuerId: "usi-1",
      visibility: "disabled",
    });
    mockMcpServersUpdate.mockImplementation((request) =>
      Promise.resolve({
        id: "mcp-server-1",
        slug: "mcp-server-slug",
        projectId: "proj-1",
        remoteMcpServerId: "rms-1",
        userSessionIssuerId: "usi-1",
        visibility: request.updateMcpServerForm.visibility,
      }),
    );
    mockProbeURL.mockResolvedValue({ outcome: "mcp_available" });
    mockCreateServerHeader.mockResolvedValue({ id: "header-1" });
    // No OAuth metadata → auto-config skips silently.
    mockDiscoverProtectedResourceMetadata.mockResolvedValue({
      available: false,
    });
    mockMcpEndpointsCreate.mockResolvedValue({
      id: "endpoint-1",
      slug: "test-org-abc123",
    });
    mockDeleteServer.mockResolvedValue(undefined);
    mockUnproxiedCreateServer.mockResolvedValue({
      id: "unproxied-1",
      slug: "unproxied-slug",
      url: "https://mcp.figma.com/mcp",
      name: "Figma",
    });
    mockUnproxiedDeleteServer.mockResolvedValue(undefined);
    mockFetchImageFromURL.mockResolvedValue({ asset: { id: "asset-1" } });
    mockMcpMetadataSet.mockResolvedValue({ mcpServerId: "mcp-server-1" });
  });

  // -------------------------------------------------------------------------
  // initial state
  // -------------------------------------------------------------------------

  it("cancels pending admission on reset", async () => {
    const servers = [makeServer()];
    let admit!: (value: boolean) => void;
    const beforeInstall = () =>
      new Promise<boolean>((resolve) => {
        admit = resolve;
      });
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers, beforeInstall }),
    );
    let pending!: Promise<void>;
    act(() => {
      if (result.current.phase === "configure")
        pending = result.current.startInstall();
    });
    act(() => result.current.reset());
    await act(async () => {
      admit(true);
      await pending;
    });
    expect(mockCreateServer).not.toHaveBeenCalled();
  });

  it.each(["snowflake", "okta", "bamboohr"] as const)(
    "creates native %s disabled before account configuration without probing or OAuth",
    async (provider) => {
      const servers = [
        makeServer({
          registrySpecifier: accountSpecifiers[provider],
          remotes: [
            remote(
              provider === "okta"
                ? oktaRemoteTemplate
                : provider === "bamboohr"
                  ? bambooHRRemoteTemplate
                  : snowflakeRemoteTemplate,
            ),
          ],
        }),
      ];
      const initialConfiguration = { identityMode: "user" as const };
      const { result } = renderHook(() =>
        useRemoteMcpInstallWorkflow({
          servers,
          accountSetupEnabled: true,
          initialConfiguration,
        }),
      );
      await act(async () => {
        if (result.current.phase !== "configure")
          throw new Error("Expected configure");
        await result.current.startInstall();
      });
      expect(mockCreateServer).toHaveBeenCalledWith(
        {
          createServerForm: {
            name: accountSpecifiers[provider],
            url: accountSetupUrls[provider],
            transportType: "streamable-http",
            registrySpecifier: accountSpecifiers[provider],
            registryVersion: "1.0.0",
          },
        },
        undefined,
        undefined,
      );
      expect(mockMcpServersCreate).toHaveBeenCalledWith(
        expect.objectContaining({
          createMcpServerForm: expect.objectContaining({
            remoteMcpServerId: "rms-1",
            visibility: "disabled",
          }),
        }),
        undefined,
        undefined,
      );
      expect(mockProbeURL).not.toHaveBeenCalled();
      expect(mockDiscoverProtectedResourceMetadata).not.toHaveBeenCalled();
      expect(mockCommitIdentity).not.toHaveBeenCalled();
      expect(mockMcpServersUpdate).not.toHaveBeenCalled();
      expect(result.current.phase).toBe("complete");
      if (result.current.phase !== "complete")
        throw new Error("Expected complete");
      expect(result.current.statuses[0]).toMatchObject({
        mcpServerId: "mcp-server-1",
        remoteUrl: accountSetupUrls[provider],
        identityMode: "user",
        setupRequired: expect.any(String),
      });
    },
  );

  it("retains Snowflake customize intent for server Setup instead of opening a competing editor", async () => {
    const servers = [
      makeServer({
        registrySpecifier: "com.snowflake/cortex-mcp",
        remotes: [remote(snowflakeRemoteTemplate)],
      }),
    ];
    const initialConfiguration = { identityMode: "user" as const };
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        initialConfiguration,
        accountSetupEnabled: true,
        offerGuardrails: true,
      }),
    );
    act(() => {
      if (result.current.phase === "configure")
        result.current.continueToGuardrails?.();
    });
    await act(async () => {
      if (result.current.phase !== "guardrails")
        throw new Error("Expected guardrails");
      expect(await result.current.installForCustomizing()).toEqual([]);
    });
    if (result.current.phase !== "complete")
      throw new Error("Expected complete");
    expect(result.current.statuses[0]?.setupPolicy?.categories).toEqual(
      new Set(["secrets", "pii"]),
    );
    expect(mockCreatePolicy).not.toHaveBeenCalled();
  });

  it("retains accepted servers when policy creation fails", async () => {
    const servers = [makeServer()];
    const beforeInstall = vi.fn().mockResolvedValue(true);
    mockCreatePolicy.mockImplementation(async () => {
      throw new Error("Policy unavailable");
    });
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        beforeInstall,
        offerGuardrails: true,
      }),
    );
    act(() => {
      if (result.current.phase === "configure")
        result.current.continueToGuardrails?.();
    });
    await act(async () => {
      if (result.current.phase === "guardrails")
        await result.current.installWithGuardrail();
    });
    expect(beforeInstall).toHaveBeenCalledOnce();
    expect(mockCreatePolicy).toHaveBeenCalledOnce();
    expect(mockMcpServersCreate).toHaveBeenCalledOnce();
    expect(mockMcpServersCreate.mock.invocationCallOrder[0]).toBeLessThan(
      mockCreatePolicy.mock.invocationCallOrder[0]!,
    );
    expect(mockDeleteServer).not.toHaveBeenCalled();
    expect(result.current.phase).toBe("complete");
    if (result.current.phase === "complete") {
      expect(result.current.statuses[0]?.status).toBe("completed");
      expect(result.current.guardrail?.status).toBe("failed");
    }
  });

  it("blocks creation when submit admission fails", async () => {
    const servers = [makeServer()];
    const beforeInstall = vi.fn().mockResolvedValue(false);
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers, beforeInstall }),
    );
    await act(async () => {
      if (result.current.phase === "configure")
        await result.current.startInstall();
    });
    expect(beforeInstall).toHaveBeenCalledOnce();
    expect(mockCreateServer).not.toHaveBeenCalled();
    expect(mockMcpServersCreate).not.toHaveBeenCalled();
  });

  it("starts in configure phase with no configs", () => {
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers: EMPTY_SERVERS }),
    );
    const state = result.current;
    expect(state.phase).toBe("configure");
    if (state.phase !== "configure") throw new Error("unexpected phase");
    expect(state.serverConfigs).toEqual([]);
    expect(state.canInstall).toBe(false);
  });

  it("initializes configs from servers using title with specifier fallback", () => {
    const servers = [
      makeServer({ title: "My Server" }),
      makeServer({ title: undefined, registrySpecifier: "org/fallback" }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );
    const state = result.current;
    if (state.phase !== "configure") throw new Error("unexpected phase");
    expect(state.serverConfigs.map((c) => c.name)).toEqual([
      "My Server",
      "org/fallback",
    ]);
    expect(state.canInstall).toBe(true);
  });

  it("applies a name suffix to installed server configs", () => {
    const servers = [makeServer({ title: "My Server" })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        serverNameSuffix: "_Governed",
      }),
    );
    if (result.current.phase !== "configure") {
      throw new Error("unexpected phase");
    }
    expect(result.current.serverConfigs[0]?.name).toBe("My Server_Governed");
  });

  it("defaults Gem to User Identity", () => {
    const servers = [
      makeServer({
        registrySpecifier: "com.gem/mcp",
        remotes: [remote("https://mcp.gem.com/mcp")],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );
    if (result.current.phase !== "configure") {
      throw new Error("unexpected phase");
    }
    expect(result.current.serverConfigs[0]?.identityMode).toBe("user");
  });

  it.each([
    "https://mcp.vanta.com/mcp",
    "https://mcp.eu.vanta.com/mcp",
    "https://mcp.aus.vanta.com/mcp",
  ])("defaults Vanta User Identity for %s", (url) => {
    const servers = [
      makeServer({
        registrySpecifier: "com.vanta/mcp",
        remotes: [remote(url)],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );
    if (result.current.phase !== "configure") {
      throw new Error("unexpected phase");
    }
    expect(result.current.serverConfigs[0]?.identityMode).toBe("user");
  });

  it("blocks install when no server has a compatible remote", () => {
    const servers = [makeServer({ remotes: [] })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );
    const state = result.current;
    if (state.phase !== "configure") throw new Error("unexpected phase");
    expect(state.canInstall).toBe(false);
  });

  it("reports endpoint-less servers as failed and installs the rest", async () => {
    const servers = [
      makeServer({ title: "No Endpoint", remotes: [] }),
      makeServer({
        title: "Good",
        remotes: [remote("https://good.example/mcp")],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );
    const state = result.current;
    if (state.phase !== "configure") throw new Error("unexpected phase");
    expect(state.canInstall).toBe(true);

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockCreateServer).toHaveBeenCalledTimes(1);
    const complete = result.current;
    if (complete.phase !== "complete") throw new Error("unexpected phase");
    const byName = new Map(complete.statuses.map((s) => [s.name, s]));
    expect(byName.get("Good")).toMatchObject({ status: "completed" });
    expect(byName.get("No Endpoint")).toMatchObject({ status: "failed" });
    expect(byName.get("No Endpoint")!.error).toContain(
      "compatible remote endpoint",
    );
  });

  // -------------------------------------------------------------------------
  // multi-remote partitioning
  // -------------------------------------------------------------------------

  it("routes multi-remote servers through the selectRemotes phase", () => {
    const servers = [
      makeServer({
        remotes: [
          remote("https://a.example/mcp"),
          remote("https://b.example/mcp"),
        ],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );
    expect(result.current.phase).toBe("selectRemotes");
  });

  it("honors the caller's User Identity default for a single manual-auth source", () => {
    const servers = [
      makeServer({
        supportsDcr: false,
        remotes: [
          remote(
            "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
          ),
        ],
      }),
    ];
    const initialConfiguration = { identityMode: "user" as const };
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers, initialConfiguration }),
    );
    expect(result.current.phase).toBe("configure");
    if (result.current.phase !== "configure")
      throw new Error("unexpected phase");
    expect(result.current.serverConfigs[0]!.identityMode).toBe("user");
    expect(result.current.serverConfigs[0]!.remotes).toHaveLength(1);
  });

  it.each(["none", "agent"] as const)(
    "preserves %s and the name through the original endpoint selection",
    (identityMode) => {
      const servers = [
        makeServer({
          supportsDcr: false,
          remotes: [
            remote("https://a.example/mcp"),
            remote("https://b.example/mcp"),
          ],
        }),
      ];
      const initialConfiguration = { identityMode, name: "Chosen name" };
      const { result } = renderHook(() =>
        useRemoteMcpInstallWorkflow({ servers, initialConfiguration }),
      );
      act(() => {
        if (result.current.phase !== "selectRemotes")
          throw new Error("unexpected phase");
        result.current.updateCurrentConfig({
          selectedRemoteUrls: new Set([servers[0]!.remotes![1]!.url]),
        });
      });
      act(() => {
        if (result.current.phase !== "selectRemotes")
          throw new Error("unexpected phase");
        result.current.nextServer();
      });
      if (result.current.phase !== "configure")
        throw new Error("unexpected phase");
      expect(result.current.serverConfigs[0]).toMatchObject({
        identityMode,
        name: "Chosen name",
        remotes: [servers[0]!.remotes![1]],
      });
    },
  );

  it.each(["native", "hosted"] as const)(
    "keeps %s endpoint choices and header input when Manual and Shared credential switch",
    (integration) => {
      const remotes =
        integration === "native"
          ? [
              remote(
                "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
              ),
              remote(
                "https://api.salesforce.com/platform/mcp/v1/platform/sobject-all",
              ),
              remote(
                "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all",
              ),
            ]
          : [
              remote("https://app.getgram.ai/mcp/speakeasy-team-salesforce", [
                "MCP-Instance-URL",
              ]),
            ];
      const servers = [makeServer({ remotes })];
      const initialConfiguration = { identityMode: "none" as const };
      const { result } = renderHook(() =>
        useRemoteMcpInstallWorkflow({ servers, initialConfiguration }),
      );
      const selected = integration === "native" ? remotes.slice(0, 2) : remotes;
      if (integration === "native") {
        act(() => {
          if (result.current.phase !== "selectRemotes")
            throw new Error("unexpected phase");
          result.current.updateCurrentConfig({
            selectedRemoteUrls: new Set(selected.map((item) => item.url)),
          });
        });
        act(() => {
          if (result.current.phase !== "selectRemotes")
            throw new Error("unexpected phase");
          result.current.nextServer();
        });
      }
      act(() => {
        if (result.current.phase !== "configure")
          throw new Error("unexpected phase");
        result.current.updateServerConfig(0, {
          name: "Chosen Salesforce name",
        });
        if (integration === "hosted")
          result.current.setHeaderValue(
            0,
            remotes[0]!.url,
            "MCP-Instance-URL",
            "https://example.my.salesforce.com",
          );
      });
      for (const identityMode of ["agent", "none"] as const) {
        act(() => {
          if (result.current.phase !== "configure")
            throw new Error("unexpected phase");
          result.current.updateServerConfig(0, { identityMode });
        });
        expect(result.current.phase).toBe("configure");
        if (result.current.phase !== "configure")
          throw new Error("unexpected phase");
        expect(result.current.serverConfigs[0]).toMatchObject({
          identityMode,
          name: "Chosen Salesforce name",
          remotes: selected,
          headerValues:
            integration === "hosted"
              ? {
                  [headerValueKey(remotes[0]!.url, "MCP-Instance-URL")]:
                    "https://example.my.salesforce.com",
                }
              : {},
        });
      }
    },
  );

  it("automatically installs every endpoint for unrelated providers", async () => {
    const remotes = [
      remote("https://a.example/mcp"),
      remote("https://b.example/mcp"),
    ];
    const servers = [makeServer({ remotes })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        autoSelectRemotes: true,
        serverNameSuffix: "_Governed",
      }),
    );
    expect(result.current.phase).toBe("configure");

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    expect(
      mockCreateServer.mock.calls.map(
        ([request]) => request.createServerForm.url,
      ),
    ).toEqual(remotes.map((remote) => remote.url));
  });

  it("automatically installs only Postman US Minimal", async () => {
    const minimal = remote("https://mcp.postman.com/minimal");
    const servers = [
      makeServer({
        registrySpecifier: "com.postman/mcp",
        remotes: [minimal, remote("https://mcp.postman.com/mcp")],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers, autoSelectRemotes: true }),
    );
    expect(result.current.phase).toBe("configure");

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    expect(mockCreateServer).toHaveBeenCalledOnce();
    expect(mockCreateServer.mock.calls[0]?.[0].createServerForm.url).toBe(
      minimal.url,
    );
  });

  it("installs Postman Full only after it is explicitly selected", async () => {
    const minimal = remote("https://mcp.postman.com/minimal");
    const full = remote("https://mcp.postman.com/mcp");
    const servers = [
      makeServer({
        registrySpecifier: "com.postman/mcp",
        remotes: [minimal, full],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );
    expect(result.current.phase).toBe("selectRemotes");
    if (result.current.phase !== "selectRemotes")
      throw new Error("unexpected phase");
    expect(result.current.multiRemoteConfigs[0]?.selectedRemoteUrls).toEqual(
      new Set([minimal.url]),
    );

    act(() => {
      if (result.current.phase !== "selectRemotes")
        throw new Error("unexpected phase");
      result.current.updateCurrentConfig({
        selectedRemoteUrls: new Set([full.url]),
      });
    });
    act(() => {
      if (result.current.phase !== "selectRemotes")
        throw new Error("unexpected phase");
      result.current.nextServer();
    });

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    expect(mockCreateServer).toHaveBeenCalledOnce();
    expect(mockCreateServer.mock.calls[0]?.[0].createServerForm.url).toBe(
      full.url,
    );
  });

  it("moves to configure once endpoints are selected", () => {
    const servers = [
      makeServer({
        title: "Multi",
        remotes: [
          remote("https://a.example/mcp"),
          remote("https://b.example/mcp"),
        ],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );
    let state = result.current;
    if (state.phase !== "selectRemotes") throw new Error("unexpected phase");
    act(() => {
      if (result.current.phase !== "selectRemotes") return;
      result.current.updateCurrentConfig({
        selectedRemoteUrls: new Set(["https://a.example/mcp"]),
      });
    });
    act(() => {
      if (result.current.phase !== "selectRemotes") return;
      result.current.nextServer();
    });
    state = result.current;
    expect(state.phase).toBe("configure");
    if (state.phase !== "configure") throw new Error("unexpected phase");
    expect(state.serverConfigs).toHaveLength(1);
    expect(state.serverConfigs[0]!.remotes.map((r) => r.url)).toEqual([
      "https://a.example/mcp",
    ]);
  });

  // -------------------------------------------------------------------------
  // install
  // -------------------------------------------------------------------------

  async function startInstall(result: {
    current: ReturnType<typeof useRemoteMcpInstallWorkflow>;
  }) {
    await act(async () => {
      if (result.current.phase !== "configure") {
        throw new Error("unexpected phase");
      }
      await result.current.startInstall();
    });
  }

  it.each([
    ["test/server", ""],
    ["", "1.0.0"],
    ["  ", "  "],
  ])(
    "omits an incomplete catalogue origin (%j, %j)",
    async (registrySpecifier, version) => {
      const servers = [
        makeServer({ title: "My Server", registrySpecifier, version }),
      ];
      const { result } = renderHook(() =>
        useRemoteMcpInstallWorkflow({ servers }),
      );

      await startInstall(result);

      await waitFor(() => expect(mockCreateServer).toHaveBeenCalled());
      const form = mockCreateServer.mock.calls[0]?.[0].createServerForm;
      expect(form).not.toHaveProperty("registrySpecifier");
      expect(form).not.toHaveProperty("registryVersion");
    },
  );

  it("probes, creates disabled, then enables a remote MCP server", async () => {
    const servers = [makeServer({ title: "My Server" })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockCreateServer).toHaveBeenCalledWith(
      {
        createServerForm: {
          name: "My Server",
          url: "https://mcp.example.com/mcp",
          transportType: "streamable-http",
          registrySpecifier: "test/server",
          registryVersion: "1.0.0",
        },
      },
      undefined,
      undefined,
    );
    expect(mockMcpServersCreate).toHaveBeenCalledWith(
      {
        createMcpServerForm: expect.objectContaining({
          name: "My Server",
          remoteMcpServerId: "rms-1",
          visibility: "disabled",
        }),
      },
      undefined,
      undefined,
    );
    expect(mockProbeURL).toHaveBeenCalledWith(
      { probeURLForm: { url: "https://mcp.example.com/mcp" } },
      undefined,
      undefined,
    );
    expect(mockMcpServersUpdate).toHaveBeenCalledWith(
      {
        updateMcpServerForm: expect.objectContaining({
          id: "mcp-server-1",
          visibility: "private",
        }),
      },
      undefined,
      undefined,
    );
    expect(mockMcpEndpointsCreate).toHaveBeenCalledTimes(1);

    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.statuses).toHaveLength(1);
    expect(state.statuses[0]).toMatchObject({
      status: "completed",
      mcpServerId: "mcp-server-1",
      mcpServerParam: "mcp-server-slug",
    });
    expect(state.statuses[0]!.mcpEndpointUrl).toContain("/mcp/test-org-abc123");
  });

  // User Identity is only reached when probing says the upstream wants auth
  // and the discovery chain answers; without this the install settles on No
  // Identity and never gets near the commit.
  function stubUserIdentityDiscovery() {
    mockProbeURL.mockResolvedValue({ outcome: "authentication_required" });
    mockDiscoverProtectedResourceMetadata.mockResolvedValue({
      available: true,
      metadata: {
        authorizationServers: ["https://id.example.com"],
        scopesSupported: ["resource.read"],
      },
    });
    mockFetchIssuerMetadata.mockResolvedValue({
      issuer: "https://id.example.com",
      authorizationEndpoint: "https://id.example.com/authorize",
      tokenEndpoint: "https://id.example.com/token",
      registrationEndpoint: "https://id.example.com/register",
      tokenEndpointAuthMethodsSupported: ["client_secret_basic"],
    });
    mockGetIssuer.mockRejectedValue(
      Object.assign(new Error("not found"), { statusCode: 404 }),
    );
    mockCommitIdentity.mockResolvedValue({
      status: "registered",
      registrationMethod: "dcr",
      manualSetupRequired: false,
    });
  }

  it("names no MCP sign-in, so the server picks the organization's", async () => {
    stubUserIdentityDiscovery();
    const servers = [makeServer({ title: "My Server", supportsDcr: true })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockMcpServersCreate).toHaveBeenCalledWith(
      {
        createMcpServerForm: expect.not.objectContaining({
          userSessionIssuerId: expect.anything(),
        }),
      },
      undefined,
      undefined,
    );
    // The server decides whether this caller may bind a client to the shared
    // organization issuer, so setup still reaches the identity commit.
    expect(mockCommitIdentity).toHaveBeenCalledWith(
      {
        commitServerIdentityConfigurationForm: expect.objectContaining({
          mcpServerId: "mcp-server-1",
          clientMode: "auto",
        }),
      },
      undefined,
      undefined,
    );
  });

  it.each(["dcr", "cimd"] as const)(
    "commits %s User Identity atomically before enabling the server",
    async (method) => {
      mockProbeURL.mockResolvedValue({ outcome: "authentication_required" });
      mockDiscoverProtectedResourceMetadata.mockResolvedValue({
        available: true,
        metadata: {
          authorizationServers: ["https://id.example.com"],
          scopesSupported: ["resource.read"],
        },
      });
      mockFetchIssuerMetadata.mockResolvedValue({
        issuer: "https://id.example.com",
        authorizationEndpoint: "https://id.example.com/authorize",
        tokenEndpoint: "https://id.example.com/token",
        registrationEndpoint:
          method === "dcr" ? "https://id.example.com/register" : undefined,
        clientIdMetadataDocumentSupported: method === "cimd",
        tokenEndpointAuthMethodsSupported:
          method === "cimd" ? ["none"] : ["client_secret_basic"],
      });
      mockGetIssuer.mockRejectedValue(
        Object.assign(new Error("not found"), { statusCode: 404 }),
      );
      mockCommitIdentity.mockResolvedValue({
        status: "registered",
        registrationMethod: method,
        manualSetupRequired: false,
      });
      const servers = [
        makeServer({
          title: "Authenticated",
          supportsDcr: method === "dcr",
          supportsCimd: method === "cimd",
        }),
      ];
      const { result } = renderHook(() =>
        useRemoteMcpInstallWorkflow({ servers }),
      );

      await startInstall(result);
      await waitFor(() => expect(result.current.phase).toBe("complete"));

      expect(mockCommitIdentity).toHaveBeenCalledWith(
        {
          commitServerIdentityConfigurationForm: expect.objectContaining({
            mcpServerId: "mcp-server-1",
            clientMode: "auto",
            createProvider: expect.objectContaining({
              issuer: "https://id.example.com",
            }),
          }),
        },
        undefined,
        undefined,
      );
      // Discovered scopes are not copied onto the client; each sign-in
      // resolves them live.
      expect(
        mockCommitIdentity.mock.calls[0]![0]
          .commitServerIdentityConfigurationForm.clientConfiguration.scope,
      ).toBeUndefined();
      expect(mockMcpServersUpdate).toHaveBeenCalledOnce();
      expect(mockCommitIdentity.mock.invocationCallOrder[0]).toBeLessThan(
        mockMcpServersUpdate.mock.invocationCallOrder[0]!,
      );
    },
  );

  it("blocks guided identity setup before admission or resource creation during support", async () => {
    session.organizationOverride = true;
    const servers = [makeServer({ title: "My Server" })];
    const beforeInstall = vi.fn().mockResolvedValue(true);
    const initialConfiguration = { identityMode: "user" } as const;
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        beforeInstall,
        initialConfiguration,
      }),
    );
    const state = result.current;
    if (state.phase !== "configure") throw new Error("unexpected phase");
    expect(state.canInstall).toBe(false);
    expect(state.installBlockedReason).toContain("Support sessions");
    await act(async () => {
      await state.startInstall();
    });
    expect(beforeInstall).not.toHaveBeenCalled();
    expect(mockCreateServer).not.toHaveBeenCalled();
    expect(mockMcpServersCreate).not.toHaveBeenCalled();
  });

  it("installs without identity setup during support", async () => {
    session.organizationOverride = true;
    const servers = [makeServer({ title: "My Server" })];
    const initialConfiguration = { identityMode: "none" } as const;
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        initialConfiguration,
      }),
    );
    const state = result.current;
    if (state.phase !== "configure") throw new Error("unexpected phase");
    expect(state.canInstall).toBe(true);
    expect(state.installBlockedReason).toBeUndefined();
    await act(async () => {
      await state.startInstall();
    });
    expect(mockMcpServersCreate).toHaveBeenCalledOnce();
    expect(result.current.phase).toBe("complete");
    expect(mockCommitIdentity).not.toHaveBeenCalled();
  });

  it("keeps the visible No Identity choice when probing requires authentication", async () => {
    mockProbeURL.mockResolvedValue({ outcome: "authentication_required" });
    const servers = [makeServer({ supportsDcr: false })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    expect(mockCommitIdentity).not.toHaveBeenCalled();
    expect(mockMcpServersUpdate).toHaveBeenCalledWith(
      {
        updateMcpServerForm: expect.objectContaining({
          id: "mcp-server-1",
          visibility: "private",
        }),
      },
      undefined,
      undefined,
    );
  });

  it("retains a User Identity install disabled when registration fails", async () => {
    mockDiscoverProtectedResourceMetadata.mockResolvedValue({
      available: true,
      metadata: { authorizationServers: ["https://id.example.com"] },
    });
    mockFetchIssuerMetadata.mockResolvedValue({
      issuer: "https://id.example.com",
      authorizationEndpoint: "https://id.example.com/authorize",
      tokenEndpoint: "https://id.example.com/token",
      registrationEndpoint: "https://id.example.com/register",
    });
    mockGetIssuer.mockRejectedValue(
      Object.assign(new Error("not found"), { statusCode: 404 }),
    );
    mockCommitIdentity.mockResolvedValue({
      manualSetupRequired: false,
      registrationMethod: "dcr",
      failure: {
        outcome: "refused",
        reason: "authorization_rejected",
        retryable: false,
      },
    });
    const servers = [makeServer({ supportsDcr: true })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.statuses[0]).toMatchObject({
      status: "failed",
      mcpServerId: "mcp-server-1",
      mcpServerParam: "mcp-server-slug",
      error: expect.stringContaining("Server retained disabled"),
    });
    expect(mockMcpServersUpdate).not.toHaveBeenCalled();
    expect(mockCommitIdentity).toHaveBeenCalledOnce();
  });

  it("does not create a server when the preflight probe is unreachable", async () => {
    mockProbeURL.mockResolvedValue({
      outcome: "unreachable",
      reason: "timeout",
    });
    const servers = [makeServer()];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    expect(mockCreateServer).not.toHaveBeenCalled();
    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.statuses[0]).toMatchObject({
      status: "failed",
      error: "The Remote MCP server is unreachable.",
    });
  });

  it("creates an unproxied MCP server for Figma instead of a remote one", async () => {
    const servers = [
      makeServer({
        title: "Figma",
        registrySpecifier: "com.figma.mcp/mcp",
        remotes: [remote("https://mcp.figma.com/mcp")],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockUnproxiedCreateServer).toHaveBeenCalledWith(
      {
        createUnproxiedMcpServerForm: {
          name: "Figma",
          url: "https://mcp.figma.com/mcp",
          description: "A test server",
        },
      },
      undefined,
      undefined,
    );
    expect(mockCreateServer).not.toHaveBeenCalled();
    expect(mockMcpServersCreate).toHaveBeenCalledWith(
      {
        createMcpServerForm: expect.objectContaining({
          name: "Figma",
          unproxiedMcpServerId: "unproxied-1",
          visibility: "public",
        }),
      },
      undefined,
      undefined,
    );
    expect(mockMcpEndpointsCreate).not.toHaveBeenCalled();
  });

  // -------------------------------------------------------------------------
  // catalog icon persistence
  // -------------------------------------------------------------------------

  it.each(["https://mcp.example.com/mcp", "https://mcp.figma.com/mcp"])(
    "keeps catalog icons live instead of copying them on install: %s",
    async (url) => {
      const servers = [
        makeServer({
          title: "My Server",
          iconUrl: "https://cdn.example/logo.png",
          remotes: [remote(url)],
        }),
      ];
      const { result } = renderHook(() =>
        useRemoteMcpInstallWorkflow({ servers }),
      );
      await startInstall(result);
      await waitFor(() => expect(result.current.phase).toBe("complete"));
      expect(mockFetchImageFromURL).not.toHaveBeenCalled();
      expect(mockMcpMetadataSet).not.toHaveBeenCalled();
    },
  );

  it("sends gram-project request options for cross-project installs", async () => {
    const servers = [makeServer()];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers, projectSlug: "other-proj" }),
    );

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockCreateServer).toHaveBeenCalledWith(
      expect.anything(),
      undefined,
      { headers: { "gram-project": "other-proj" } },
    );
    expect(mockCreateServer).toHaveBeenCalledWith(
      expect.anything(),
      undefined,
      {
        headers: { "gram-project": "other-proj" },
      },
    );
  });

  it("creates header records only for filled-in values", async () => {
    const url = "https://mcp.example.com/mcp";
    const servers = [
      makeServer({ remotes: [remote(url, ["X-API-Key", "X-Optional"])] }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    act(() => {
      if (result.current.phase !== "configure") return;
      result.current.setHeaderValue(0, url, "X-API-Key", "secret-value");
    });

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockCreateServerHeader).toHaveBeenCalledTimes(1);
    expect(mockCreateServerHeader).toHaveBeenCalledWith(
      {
        createServerHeaderForm: {
          remoteMcpServerId: "rms-1",
          name: "X-API-Key",
          description: undefined,
          isSecret: true,
          isRequired: true,
          value: "secret-value",
        },
      },
      undefined,
      undefined,
    );
  });

  it("never creates an Authorization header record, even without DCR", async () => {
    const url = "https://mcp.example.com/mcp";
    const servers = [
      makeServer({
        supportsDcr: false,
        remotes: [remote(url, ["Authorization"])],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    // Even a (theoretically) entered value for a filtered header is ignored.
    act(() => {
      if (result.current.phase !== "configure") return;
      result.current.setHeaderValue(0, url, "Authorization", "Bearer x");
    });

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockCreateServerHeader).not.toHaveBeenCalled();
  });

  it("rolls back the remote MCP server when linking the mcp server fails", async () => {
    mockMcpServersCreate.mockRejectedValue(new Error("boom"));
    const servers = [makeServer()];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockDeleteServer).toHaveBeenCalledWith(
      { id: "rms-1" },
      undefined,
      undefined,
    );
    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.statuses[0]).toMatchObject({ status: "failed" });
    expect(state.statuses[0]!.error).toContain("boom");
  });

  it("replaces a chosen Shadow MCP server with the added server", async () => {
    mockSetShadowMCPOfficialServer.mockResolvedValue(undefined);
    const servers = [makeServer({ title: "Example Official" })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        shadowMCPReplacements: SHADOW_REPLACEMENTS,
      }),
    );

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    // The added server becomes the official version, which blocks direct use.
    expect(mockSetShadowMCPOfficialServer).toHaveBeenCalledWith(
      {
        setShadowMCPOfficialServerForm: {
          projectId: "proj-1",
          serverUrl: "https://mcp.example.com/mcp/",
          mcpServerId: "mcp-server-1",
        },
      },
      undefined,
      undefined,
    );
    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.shadowReplacements).toEqual([
      {
        status: "replaced",
        shadowName: "Example",
        shadowServerSlug: "mcp-example-com-mcp-12345678",
        serverName: "Example Official",
      },
    ]);
  });

  it("links a Shadow MCP server once when several endpoints match it", async () => {
    mockSetShadowMCPOfficialServer.mockResolvedValue(undefined);
    const servers = [
      makeServer({
        remotes: [
          remote("https://mcp.example.com/mcp"),
          remote("https://mcp.example.com/mcp/"),
        ],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        autoSelectRemotes: true,
        shadowMCPReplacements: DUPLICATE_SHADOW_REPLACEMENTS,
      }),
    );

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    expect(mockSetShadowMCPOfficialServer).toHaveBeenCalledOnce();
    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.shadowReplacements).toMatchObject([{ status: "replaced" }]);
  });

  it("adds the server only when the admin keeps the Shadow MCP server", async () => {
    const servers = [makeServer()];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        shadowMCPReplacements: NO_SHADOW_REPLACEMENTS,
      }),
    );

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    expect(mockMcpServersCreate).toHaveBeenCalledOnce();
    expect(mockSetShadowMCPOfficialServer).not.toHaveBeenCalled();
    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.shadowReplacements).toBeUndefined();
  });

  it("does not replace a Shadow MCP server with a server kept disabled for setup", async () => {
    mockDiscoverProtectedResourceMetadata.mockResolvedValue({
      available: true,
      metadata: { authorizationServers: ["https://id.example.com"] },
    });
    mockFetchIssuerMetadata.mockResolvedValue({
      issuer: "https://id.example.com",
      authorizationEndpoint: "https://id.example.com/authorize",
      tokenEndpoint: "https://id.example.com/token",
      registrationEndpoint: "https://id.example.com/register",
    });
    mockGetIssuer.mockRejectedValue(
      Object.assign(new Error("not found"), { statusCode: 404 }),
    );
    mockCommitIdentity.mockResolvedValue({
      manualSetupRequired: false,
      registrationMethod: "dcr",
      failure: {
        outcome: "refused",
        reason: "authorization_rejected",
        retryable: false,
      },
    });
    const servers = [makeServer({ supportsDcr: true, title: "Example" })];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        shadowMCPReplacements: SHADOW_REPLACEMENTS,
      }),
    );

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    expect(mockSetShadowMCPOfficialServer).not.toHaveBeenCalled();
    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.shadowReplacements).toMatchObject([
      { status: "setup-required", shadowName: "Example" },
    ]);
  });

  it("reports a failed replacement and keeps the added server", async () => {
    mockSetShadowMCPOfficialServer.mockRejectedValue(new Error("denied"));
    const servers = [makeServer()];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({
        servers,
        shadowMCPReplacements: SHADOW_REPLACEMENTS,
      }),
    );

    await startInstall(result);
    await waitFor(() => expect(result.current.phase).toBe("complete"));

    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.statuses[0]).toMatchObject({ status: "completed" });
    expect(state.shadowReplacements).toMatchObject([
      { status: "failed", error: "denied" },
    ]);
  });

  it("continues installing remaining servers after one fails", async () => {
    mockMcpServersCreate
      .mockRejectedValueOnce(new Error("first fails"))
      .mockResolvedValueOnce({ id: "mcp-server-2", slug: "second-slug" });
    const servers = [
      makeServer({
        title: "First",
        remotes: [remote("https://a.example/mcp")],
      }),
      makeServer({
        title: "Second",
        remotes: [remote("https://b.example/mcp")],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers }),
    );

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    const state = result.current;
    if (state.phase !== "complete") throw new Error("unexpected phase");
    expect(state.statuses.map((s) => s.status)).toEqual([
      "failed",
      "completed",
    ]);
  });

  it("creates one server per selected endpoint with per-endpoint names", async () => {
    const servers = [
      makeServer({
        title: "Salesforce",
        remotes: [
          remote("https://sf.example/core"),
          remote("https://sf.example/health-cloud"),
        ],
      }),
    ];
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers, autoSelectRemotes: true }),
    );

    await startInstall(result);

    await waitFor(() => expect(result.current.phase).toBe("complete"));
    expect(mockCreateServer).toHaveBeenCalledTimes(2);
    const names = mockCreateServer.mock.calls.map(
      (call) => call[0].createServerForm.name,
    );
    expect(names).toEqual([
      "Salesforce Salesforce Core_Governed",
      "Salesforce Health Cloud_Governed",
    ]);
  });

  // -------------------------------------------------------------------------
  // installed indicator
  // -------------------------------------------------------------------------

  it("reports servers installed by URL match, ignoring trailing slashes", () => {
    mockUseRemoteMcpServers.mockReturnValue({
      data: {
        remoteMcpServers: [{ id: "x", url: "https://mcp.example.com/mcp/" }],
      },
    } as ReturnType<typeof useRemoteMcpServers>);

    const installed = makeServer();
    const notInstalled = makeServer({
      registrySpecifier: "test/other",
      remotes: [remote("https://other.example/mcp")],
    });
    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers: EMPTY_SERVERS }),
    );

    expect(result.current.isServerAlreadyInstalled(installed)).toBe(true);
    expect(result.current.isServerAlreadyInstalled(notInstalled)).toBe(false);
  });

  it("reports a toolset-backed server as already installed", () => {
    mockUseRemoteMcpServers.mockReturnValue({
      data: { remoteMcpServers: [] },
    } as unknown as ReturnType<typeof useRemoteMcpServers>);
    mockUseMcpServers.mockReturnValue({
      data: {
        mcpServers: [
          {
            toolset: { registrySpecifier: "test/server" },
          },
        ],
      },
    } as unknown as ReturnType<typeof useMcpServers>);

    const { result } = renderHook(() =>
      useRemoteMcpInstallWorkflow({ servers: EMPTY_SERVERS }),
    );

    expect(result.current.isServerAlreadyInstalled(makeServer())).toBe(true);
  });
});
