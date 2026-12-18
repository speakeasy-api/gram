import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DistributeServersStep } from "./distribute-servers-step";

const serverState = vi.hoisted(() => ({
  catalog: { data: { servers: [] as Array<Record<string, unknown>> } },
  workflow: {
    phase: "configure",
    canInstall: false,
    statuses: [] as Array<Record<string, unknown>>,
    startInstall: vi.fn(),
    reset: vi.fn(),
  },
  client: {
    plugins: {
      listPlugins: vi.fn(),
      createPlugin: vi.fn(),
      getPlugin: vi.fn(),
      addPluginServer: vi.fn(),
      publishPlugins: vi.fn(),
    },
  },
  plugins: {
    data: { plugins: [] as Array<{ id: string; isDefault: boolean }> },
  },
  plugin: { data: { servers: [] as Array<{ mcpServerId: string }> } },
  mcpServers: {
    data: {
      mcpServers: [] as Array<{ id: string; remoteMcpServerId: string }>,
    },
  },
  remoteMcpServers: {
    data: { remoteMcpServers: [] as Array<{ id: string; url: string }> },
  },
}));

vi.mock("../step-container", () => ({
  StepContainer: ({
    children,
    onContinue,
    markDoneLabel,
  }: {
    children: ReactNode;
    onContinue: () => void;
    markDoneLabel: string;
  }) => (
    <>
      {children}
      <button onClick={onContinue}>{markDoneLabel}</button>
    </>
  ),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => serverState.client,
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));
vi.mock("@/pages/catalog/hooks", () => ({
  useListMCPCatalog: () => ({
    data: serverState.catalog.data,
    isLoading: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));
vi.mock("@/pages/catalog/useRemoteMcpInstallWorkflow", () => ({
  useRemoteMcpInstallWorkflow: () => serverState.workflow,
}));
vi.mock("@gram/client/react-query/mcpServers", () => ({
  useMcpServers: () => serverState.mcpServers,
}));
vi.mock("../marketplace-section", () => ({
  MarketplaceSection: () => null,
}));
vi.mock("@gram/client/react-query/remoteMcpServers", () => ({
  useRemoteMcpServers: () => serverState.remoteMcpServers,
}));
vi.mock("@gram/client/react-query/publishStatus", () => ({
  usePublishStatus: () => ({ data: undefined }),
}));
vi.mock("@gram/client/react-query/plugins", () => ({
  usePlugins: () => serverState.plugins,
  invalidateAllPlugins: vi.fn(),
}));
vi.mock("@gram/client/react-query/plugin", () => ({
  usePlugin: () => serverState.plugin,
  invalidateAllPlugin: vi.fn(),
}));

afterEach(cleanup);

beforeEach(() => {
  serverState.catalog.data.servers = [];
  serverState.workflow.phase = "configure";
  serverState.workflow.canInstall = false;
  serverState.workflow.statuses = [];
  serverState.workflow.startInstall.mockReset();
  serverState.workflow.reset.mockReset();
  serverState.client.plugins.listPlugins.mockReset();
  serverState.client.plugins.createPlugin.mockReset();
  serverState.client.plugins.getPlugin.mockReset();
  serverState.client.plugins.addPluginServer.mockReset();
  serverState.client.plugins.publishPlugins.mockReset();
  serverState.plugins.data.plugins = [];
  serverState.plugin.data.servers = [];
  serverState.mcpServers.data.mcpServers = [];
  serverState.remoteMcpServers.data.remoteMcpServers = [];
});

function renderStep(onComplete: () => void) {
  render(
    <MemoryRouter>
      <DistributeServersStep onComplete={onComplete} />
    </MemoryRouter>,
  );
}

describe("DistributeServersStep", () => {
  it.each(["dcr", "cimd"])(
    "offers %s servers and starts their install",
    async (method) => {
      serverState.catalog.data.servers = [
        {
          registryId: "registry-1",
          registrySpecifier: "example/server",
          title: "Example Server",
          description: "Example description",
          supportsDcr: method === "dcr",
          supportsCimd: method === "cimd",
          remotes: [
            {
              url: "https://example.com/mcp",
              transportType: "streamable-http",
            },
          ],
        },
      ];
      serverState.workflow.canInstall = true;
      renderStep(() => {});

      fireEvent.click(screen.getByRole("button", { name: /Example Server/ }));
      fireEvent.click(
        screen.getByRole("button", { name: "Distribute 1 server" }),
      );

      await waitFor(() =>
        expect(serverState.workflow.startInstall).toHaveBeenCalled(),
      );
    },
  );

  it("excludes Pendo from automatic onboarding until region selection is supported", () => {
    serverState.catalog.data.servers = [
      {
        registryId: "registry-1",
        registrySpecifier: "io.pendo/mcp",
        title: "Pendo",
        description: "Pendo description",
        supportsDcr: true,
        remotes: [
          {
            url: "https://app.pendo.io/mcp/v0/shttp",
            transportType: "streamable-http",
          },
          {
            url: "https://app.eu.pendo.io/mcp/v0/shttp",
            transportType: "streamable-http",
          },
        ],
      },
    ];

    renderStep(() => {});

    expect(screen.queryByRole("button", { name: /Pendo/ })).toBeNull();
    expect(
      screen.getByText("No auto-configurable servers available."),
    ).toBeTruthy();
  });

  it("keeps Vanta out of onboarding until a region can be selected", () => {
    serverState.catalog.data.servers = [
      {
        registryId: "registry-vanta",
        registrySpecifier: "com.vanta/mcp",
        title: "Vanta",
        description: "Vanta description",
        supportsDcr: false,
        remotes: [
          {
            url: "https://mcp.vanta.com/mcp",
            transportType: "streamable-http",
          },
          {
            url: "https://mcp.eu.vanta.com/mcp",
            transportType: "streamable-http",
          },
          {
            url: "https://mcp.aus.vanta.com/mcp",
            transportType: "streamable-http",
          },
        ],
      },
    ];

    renderStep(() => {});

    expect(screen.queryByRole("button", { name: /Vanta/ })).toBeNull();
  });

  it("keeps successful deployment instructions visible until Finish completes the step", async () => {
    serverState.catalog.data.servers = [
      {
        registryId: "registry-1",
        registrySpecifier: "example/server",
        title: "Example Server",
        description: "Example description",
        supportsDcr: true,
        remotes: [
          { url: "https://example.com/mcp", transportType: "streamable-http" },
        ],
      },
    ];
    serverState.workflow.phase = "complete";
    serverState.workflow.statuses = [
      {
        status: "completed",
        mcpServerId: "mcp-server-1",
        name: "Example Server",
      },
    ];
    serverState.client.plugins.listPlugins.mockResolvedValue({
      plugins: [{ id: "plugin-1", slug: "default", isDefault: true }],
    });
    serverState.client.plugins.getPlugin.mockResolvedValue({ servers: [] });
    serverState.client.plugins.addPluginServer.mockResolvedValue(undefined);
    const onComplete = vi.fn();
    renderStep(() => void onComplete());

    fireEvent.click(screen.getByRole("button", { name: /Example Server/ }));
    fireEvent.click(
      screen.getByRole("button", { name: "Distribute 1 server" }),
    );

    expect(
      await screen.findByRole("heading", { name: "Distribute to your team" }),
    ).toBeTruthy();
    expect(onComplete).not.toHaveBeenCalled();

    fireEvent.click(await screen.findByRole("button", { name: "Finish" }));
    await waitFor(() => expect(onComplete).toHaveBeenCalledOnce());
  });
});
