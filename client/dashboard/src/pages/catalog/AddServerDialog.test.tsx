import { accountSetupUrls } from "./account-provider";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { TooltipProvider } from "@/components/ui/Tooltip";
import {
  cleanup,
  fireEvent,
  render as testingRender,
  act,
  screen,
  waitFor,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { catalogPresetState } from "@/pages/security/server-guardrails/server-guardrail-policy";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { AddServerDialog, GuardrailOutcomeNotice } from "./AddServerDialog";

const mocks = vi.hoisted(() => ({
  getServerDetails: vi.fn(),
  info: vi.fn(),
  hasScope: vi.fn(),
  onOpenChange: vi.fn(),
  reset: vi.fn(),
  startInstall: vi.fn(),
  continueToGuardrails: vi.fn(),
  skip: vi.fn(),
  installWithGuardrail: vi.fn(),
  installForCustomizing: vi.fn(),
  navigate: vi.fn(),
  updateServerConfig: vi.fn(),
  workflow: vi.fn(),
  shadowReplacement: vi.fn(),
}));

vi.mock("sonner", () => ({
  toast: { info: mocks.info, error: vi.fn(), warning: vi.fn() },
}));
vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-1", slug: "default" }),
  useSession: () => ({ user: { id: "person-1" } }),
  useOrganization: () => ({ id: "org-1", slug: "acme" }),
}));

vi.mock("@/contexts/Sdk", () => ({
  useProjectSlugForRequests: () => "default",
  useSlugs: () => ({ orgSlug: "acme", projectSlug: "default" }),
  useSdkClient: () => ({
    mcpRegistries: { getServerDetails: mocks.getServerDetails },
  }),
}));

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: mocks.hasScope,
    isLoading: false,
  }),
}));

vi.mock("react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("react-router")>()),
  useNavigate: () => mocks.navigate,
}));

vi.mock("./useRemoteMcpInstallWorkflow", () => ({
  headerValueKey: (
    serverIndex: number,
    remoteUrl: string,
    headerName: string,
  ) => `${serverIndex}:${remoteUrl}:${headerName}`,
  useRemoteMcpInstallWorkflow: (options: unknown) => mocks.workflow(options),
}));

vi.mock("./useShadowMCPReplacement", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./useShadowMCPReplacement")>()),
  useShadowMCPReplacement: (options: unknown) =>
    mocks.shadowReplacement(options),
}));

const shadowCandidate = {
  projectId: "project-1",
  remoteUrl: "https://mcp.example.test/mcp",
  shadowServerUrl: "https://mcp.example.test/mcp",
  shadowName: "Example Tools",
  shadowServerSlug: "mcp-example-test-mcp-12345678",
  userCount: 4,
};

/** Stands in for the lookup with the hook's own choice state, so clicking
 *  the checkbox changes what the install is told to replace. */
function mockShadowReplacement(
  candidates: (typeof shadowCandidate)[] = [],
  { isLoading = false }: { isLoading?: boolean } = {},
): void {
  mocks.shadowReplacement.mockImplementation(() => {
    const [replace, setReplace] = useState(true);
    return {
      candidates,
      selected: replace ? candidates : [],
      isSelected: () => replace,
      setSelected: (_: unknown, selected: boolean) => setReplace(selected),
      isLoading,
      reset: vi.fn(),
    };
  });
}

const server = {
  description: "A test server",
  registryId: "",
  registrySpecifier: "test/server",
  title: "Test Server",
  version: "1.0.0",
  meta: {},
  toolCount: 0,
  isReadOnly: false,
  supportsDcr: true,
  supportsCimd: false,
  remotes: [
    {
      url: "https://mcp.example.test/mcp",
      transportType: "streamable-http" as const,
    },
  ],
};

const salesforceServer = {
  ...server,
  registrySpecifier: "com.salesforce/hosted-mcp",
  title: "Salesforce",
  supportsDcr: false,
  remotes: [
    {
      url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
      transportType: "streamable-http" as const,
    },
    {
      url: "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-all",
      transportType: "streamable-http" as const,
    },
  ],
};

function render(ui: React.ReactElement) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const invalidate = vi.spyOn(client, "invalidateQueries");
  const wrap = (content: React.ReactElement) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>{content}</QueryClientProvider>
    </MemoryRouter>
  );
  const view = testingRender(wrap(ui));
  return {
    ...view,
    rerender: (content: React.ReactElement) => view.rerender(wrap(content)),
    invalidate,
  };
}

function renderDialog(selectedServer = server): void {
  render(
    <TooltipProvider>
      <AddServerDialog
        servers={[selectedServer]}
        open
        onOpenChange={(open) => {
          mocks.onOpenChange(open);
        }}
      />
    </TooltipProvider>,
  );
}

function mockConfigureWorkflow(selectedServer = server): void {
  mocks.workflow.mockReturnValue({
    phase: "configure",
    projectSlug: "default",
    serverConfigs: [
      {
        server: selectedServer,
        name: "Test Server",
        remotes: server.remotes,
        identityMode: "user",
        agentAuthorization: "",
        headerValues: {},
      },
    ],
    canInstall: true,
    goBack: undefined,
    isServerAlreadyInstalled: () => false,
    reset: mocks.reset,
    startInstall: mocks.startInstall,
    updateServerConfig: mocks.updateServerConfig,
  });
}

beforeEach(() => {
  sessionStorage.clear();
  mocks.hasScope.mockReturnValue(false);
  mockConfigureWorkflow();
  mockShadowReplacement();
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("catalog Add identity defaults", () => {
  const entries = [
    ["github", "https://api.githubcopilot.com/mcp"],
    ["slack", "https://mcp.slack.com/mcp"],
    ["com.salesforce/hosted-mcp", salesforceServer.remotes[0]!.url],
    [
      "com.snowflake/cortex-mcp",
      "https://{account_url}/api/v2/databases/{mcp_database}/schemas/{mcp_schema}/mcp-servers/{mcp_server_name}",
    ],
    ["com.okta/managed-mcp", "https://{yourOktaDomain}/mcp"],
    ["com.thoughtspot/mcp", "https://agent.thoughtspot.app/mcp"],
  ] as const;
  function show(
    registrySpecifier: string,
    url: string,
    props: Partial<React.ComponentProps<typeof AddServerDialog>> = {},
  ) {
    const entry = {
      ...server,
      registrySpecifier,
      supportsDcr: false,
      authSetup: "manual" as const,
      remotes: [{ url, transportType: "streamable-http" as const }],
    };
    mockConfigureWorkflow(entry);
    return render(
      <TooltipProvider>
        <AddServerDialog
          servers={[entry]}
          open
          openProviderSetup
          onOpenChange={(open) => {
            mocks.onOpenChange(open);
          }}
          {...props}
        />
      </TooltipProvider>,
    );
  }
  it.each(entries)(
    "defaults %s guided setup to User Identity",
    async (specifier, url) => {
      show(specifier, url);
      await screen.findByRole("radio", { name: /User identity/ });
      expect(mocks.workflow.mock.calls.at(-1)![0].initialConfiguration).toEqual(
        { identityMode: "user" },
      );
    },
  );
  it("defaults gateway-originated Okta setup to User Identity", async () => {
    show("com.okta/managed-mcp", "https://{yourOktaDomain}/mcp", {
      openProviderSetup: false,
      attachToGatewayId: "gateway-id",
    });
    await screen.findByRole("radio", { name: /User identity/ });
    expect(mocks.workflow.mock.calls.at(-1)![0].initialConfiguration).toEqual({
      identityMode: "user",
    });
  });
  it("keeps the selected gateway through ThoughtSpot setup", async () => {
    const thoughtspot = {
      ...server,
      registrySpecifier: "com.thoughtspot/mcp",
      title: "ThoughtSpot",
      remotes: [
        {
          url: "https://agent.thoughtspot.app/mcp",
          transportType: "streamable-http" as const,
        },
      ],
    };
    mocks.workflow.mockReturnValue({
      phase: "complete",
      reset: mocks.reset,
      statuses: [
        {
          key: "thoughtspot",
          name: "ThoughtSpot",
          identityMode: "user",
          remoteUrl: "https://agent.thoughtspot.app/mcp",
          status: "failed",
          setupRequired: "Finish ThoughtSpot setup.",
          mcpServerId: "server",
          mcpServerParam: "thoughtspot-installed",
        },
      ],
    });
    render(
      <TooltipProvider>
        <AddServerDialog
          servers={[thoughtspot]}
          open
          openProviderSetup={false}
          attachToGatewayId="gateway-id"
          onOpenChange={(open) => {
            mocks.onOpenChange(open);
          }}
        />
      </TooltipProvider>,
    );
    await waitFor(() =>
      expect(mocks.navigate).toHaveBeenCalledWith(
        "/acme/projects/default/mcp/thoughtspot-installed/setup?attachToGateway=gateway-id",
      ),
    );
    expect(mocks.onOpenChange).toHaveBeenCalledWith(false);
  });

  it("defaults X to a shared credential", async () => {
    show("com.x/mcp", "https://api.x.com/mcp");
    await screen.findByRole("radio", { name: /User identity/ });
    expect(mocks.workflow.mock.calls.at(-1)![0].initialConfiguration).toEqual({
      identityMode: "agent",
    });
  });
  it("keeps ordinary manual-auth catalog entries on their existing default", async () => {
    show("test/server", "https://mcp.example.test/mcp");
    await screen.findByRole("radio", { name: /User identity/ });
    expect(
      mocks.workflow.mock.calls.at(-1)![0].initialConfiguration,
    ).toBeUndefined();
  });
});

describe("Salesforce catalog Add entry", () => {
  function openSalesforce(
    options: Partial<React.ComponentProps<typeof AddServerDialog>> = {},
  ) {
    mockConfigureWorkflow(salesforceServer);
    const element = () => (
      <TooltipProvider>
        <AddServerDialog
          servers={[salesforceServer]}
          open
          openProviderSetup
          onOpenChange={(open) => {
            mocks.onOpenChange(open);
          }}
          {...options}
        />
      </TooltipProvider>
    );
    const view = render(element());
    return { ...view, refresh: () => view.rerender(element()) };
  }
  it("enters the existing Identity configuration with one source instead of the endpoint picker", async () => {
    openSalesforce();
    await screen.findByRole("radio", { name: /User identity/ });
    const options = mocks.workflow.mock.calls.at(-1)![0];
    expect(options.initialConfiguration).toEqual({ identityMode: "user" });
    expect(options.servers[0].remotes).toEqual([salesforceServer.remotes[0]]);
    expect(screen.queryByText("Select endpoints to include")).toBeNull();
    expect(screen.queryByLabelText("Salesforce instance URL")).toBeNull();
  });
  it("returns to guided entry when Manual changes back to User Identity", async () => {
    mocks.hasScope.mockReturnValue(true);
    const view = openSalesforce();
    await screen.findByRole("radio", { name: /User identity/ });
    fireEvent.click(screen.getByRole("radio", { name: /Manual/ }));
    const configure = mocks.workflow.mock.results.at(-1)!.value;
    configure.serverConfigs[0].identityMode = "none";
    view.refresh();
    fireEvent.click(screen.getByRole("radio", { name: /User identity/ }));
    const options = mocks.workflow.mock.calls.at(-1)![0];
    expect(options.servers[0].remotes).toEqual([salesforceServer.remotes[0]]);
    expect(options.initialConfiguration).toEqual({
      identityMode: "user",
      name: "Test Server",
    });
  });
  it("keeps the older hosted registry entry on the existing generic configuration path", async () => {
    const hosted = {
      ...salesforceServer,
      registrySpecifier: "com.pulsemcp.mirror/gram-salesforce",
      remotes: [
        {
          url: "https://app.getgram.ai/mcp/speakeasy-team-salesforce",
          transportType: "streamable-http" as const,
          headers: [
            { name: "MCP-Instance-URL", isRequired: true, isSecret: false },
          ],
        },
      ],
    };
    openSalesforce({ servers: [hosted] });
    await screen.findByRole("radio", { name: /User identity/ });
    expect(
      mocks.workflow.mock.calls.at(-1)![0].servers[0].remotes[0].headers,
    ).toEqual(hosted.remotes[0]!.headers);
    expect(
      mocks.workflow.mock.calls.at(-1)![0].initialConfiguration,
    ).toBeUndefined();
    fireEvent.click(screen.getByRole("radio", { name: /Manual/ }));
    expect(mocks.workflow.mock.calls.at(-1)![0].servers[0].remotes).toEqual(
      hosted.remotes,
    );
  });
  it("updates Manual to Shared credential in place without rebuilding the Salesforce selection", async () => {
    const view = openSalesforce();
    await screen.findByRole("radio", { name: /User identity/ });
    fireEvent.click(screen.getByRole("radio", { name: /Manual/ }));
    const configure = mocks.workflow.mock.results.at(-1)!.value;
    configure.serverConfigs[0].identityMode = "none";
    view.refresh();
    const initialConfiguration =
      mocks.workflow.mock.calls.at(-1)![0].initialConfiguration;

    fireEvent.click(screen.getByRole("radio", { name: /Shared credential/ }));
    expect(mocks.updateServerConfig).toHaveBeenLastCalledWith(0, {
      identityMode: "agent",
    });
    expect(mocks.workflow.mock.calls.at(-1)![0].initialConfiguration).toBe(
      initialConfiguration,
    );
  });
  it.each(["none", "agent"] as const)(
    "retains the original endpoint flow when Identity changes to %s",
    async (identityMode) => {
      openSalesforce();
      await screen.findByRole("radio", { name: /User identity/ });
      fireEvent.click(
        screen.getByRole("radio", {
          name: identityMode === "none" ? /Manual/ : /Shared credential/,
        }),
      );
      const options = mocks.workflow.mock.calls.at(-1)![0];
      expect(options.servers[0].remotes).toEqual(salesforceServer.remotes);
      expect(options.initialConfiguration).toEqual({
        identityMode,
        name: "Test Server",
      });
    },
  );
  it.each([
    { openProviderSetup: false },
    { bulk: true },
    { headless: true },
    { autoStartInstall: true },
  ])("leaves non-guided callers unchanged: %j", async (options) => {
    openSalesforce(options);
    await waitFor(() =>
      expect(mocks.workflow.mock.calls.at(-1)?.[0].servers).toHaveLength(1),
    );
    expect(mocks.workflow.mock.calls.at(-1)![0].servers[0].remotes).toEqual(
      salesforceServer.remotes,
    );
    expect(
      mocks.workflow.mock.calls.at(-1)![0].initialConfiguration,
    ).toBeUndefined();
  });
});

describe("AddServerDialog identity permissions", () => {
  it("marks User Identity as Default for CIMD-only servers", async () => {
    const cimdServer = { ...server, supportsDcr: false, supportsCimd: true };
    mockConfigureWorkflow(cimdServer);
    renderDialog(cimdServer);
    expect(
      await screen.findByRole("radio", { name: /User identity Default/ }),
    ).toBeDefined();
  });

  it("disables User Identity and explains project:write", async () => {
    renderDialog();

    await waitFor(() =>
      expect(
        screen.getByRole("radio", { name: /User identity/ }),
      ).toBeDefined(),
    );
    expect(
      (
        screen.getByRole("radio", {
          name: /User identity/,
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    expect(
      screen.getByText(/User identity creates an authorization server/i),
    ).toBeDefined();
    expect(
      (
        screen.getByRole("button", {
          name: "Add to Project",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
    expect(mocks.hasScope).toHaveBeenCalledWith("project:write", "project-1");
  });

  it("allows User Identity with project:write", async () => {
    mocks.hasScope.mockReturnValue(true);
    renderDialog();

    await waitFor(() =>
      expect(
        screen.getByRole("radio", { name: /User identity/ }),
      ).toBeDefined(),
    );
    expect(
      (
        screen.getByRole("radio", {
          name: /User identity/,
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);
    expect(
      screen.queryByText(/User identity creates a provider or OAuth client/i),
    ).toBeNull();
    expect(
      (
        screen.getByRole("button", {
          name: "Add to Project",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(false);
  });
});

describe("AddServerDialog guardrails", () => {
  it("continues to the guardrails step instead of installing when offered", async () => {
    mocks.hasScope.mockReturnValue(true);
    const configure = mocks.workflow();
    mocks.workflow.mockReturnValue({
      ...configure,
      continueToGuardrails: mocks.continueToGuardrails,
    });
    renderDialog();

    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));

    expect(mocks.continueToGuardrails).toHaveBeenCalledWith({
      configureSkipped: false,
    });
    expect(mocks.startInstall).not.toHaveBeenCalled();
  });

  function guardrailsPhase() {
    return {
      phase: "guardrails",
      projectSlug: "default",
      guardrail: catalogPresetState([]),
      updateGuardrail: vi.fn(),
      servers: [
        {
          key: "test/server",
          name: "Test Server",
          registrySpecifier: "test/server",
          oauth: true,
        },
      ],
      installWithGuardrail: mocks.installWithGuardrail,
      installForCustomizing: mocks.installForCustomizing,
      skip: mocks.skip,
      goBack: vi.fn(),
      isServerAlreadyInstalled: () => false,
      reset: mocks.reset,
    };
  }

  it("summarizes the recommended guardrail and installs with it", async () => {
    mocks.workflow.mockReturnValue(guardrailsPhase());
    renderDialog();

    expect(await screen.findByText("Guardrails for Test Server")).toBeDefined();
    expect(screen.getByText("OAuth")).toBeDefined();
    expect(
      screen.getByText("Create a risk policy for this server"),
    ).toBeDefined();
    expect(screen.getByText("All tools")).toBeDefined();

    fireEvent.click(screen.getByRole("button", { name: "Add to Project" }));
    expect(mocks.installWithGuardrail).toHaveBeenCalledTimes(1);
    expect(mocks.skip).not.toHaveBeenCalled();
  });

  it("logs by default and installs without a policy when switched off", async () => {
    mocks.workflow.mockReturnValue(guardrailsPhase());
    renderDialog();

    expect(await screen.findByText("Log for review · Severity")).toBeDefined();
    fireEvent.click(
      screen.getByRole("switch", { name: "Create a risk policy" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Add to Project" }));
    expect(mocks.skip).toHaveBeenCalledTimes(1);
    expect(mocks.installWithGuardrail).not.toHaveBeenCalled();
  });

  it("reenables customize now when installation is deferred without a server", async () => {
    mocks.installForCustomizing.mockResolvedValue([]);
    mocks.workflow.mockReturnValue(guardrailsPhase());
    renderDialog();
    const button = await screen.findByRole("button", { name: "customize now" });
    fireEvent.click(button);
    await waitFor(() => expect(button).toHaveProperty("disabled", false));
    fireEvent.click(button);
    await waitFor(() =>
      expect(mocks.installForCustomizing).toHaveBeenCalledTimes(2),
    );
    expect(mocks.navigate).not.toHaveBeenCalled();
  });
  it("installs, then opens the full editor pre-filled, on customize now", async () => {
    mocks.installForCustomizing.mockResolvedValue(["srv-1"]);
    mocks.workflow.mockReturnValue(guardrailsPhase());
    renderDialog();

    fireEvent.click(
      await screen.findByRole("button", { name: "customize now" }),
    );

    await waitFor(() => expect(mocks.navigate).toHaveBeenCalledTimes(1));
    const url = new URL(
      mocks.navigate.mock.calls[0]![0] as string,
      "https://x",
    );
    expect(url.pathname).toBe("/acme/projects/default/risk-policies/new");
    expect(url.searchParams.get("kind")).toBe("standard");
    expect(url.searchParams.get("mcp_server_id")).toBe("srv-1");
    expect(url.searchParams.get("action")).toBe("flag");
    expect(url.searchParams.get("name")).toBe("Test Server guardrail");
    expect(mocks.installWithGuardrail).not.toHaveBeenCalled();
  });

  it("says plainly when the guardrail could not be created", () => {
    render(
      <GuardrailOutcomeNotice
        outcome={{
          status: "failed",
          name: "Test Server guardrail",
          error: "policy limit reached",
        }}
      />,
    );

    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain("Guardrail was not created");
    expect(alert.textContent).toContain("policy limit reached");
  });

  it("confirms a created guardrail", () => {
    render(
      <GuardrailOutcomeNotice
        outcome={{ status: "created", name: "Test Server guardrail" }}
      />,
    );

    expect(screen.getByText("Guardrail created")).toBeDefined();
  });
});

describe("catalog admission", () => {
  const catalogServer = { ...server, registryId: "old-source" };
  function openCatalog() {
    return render(
      <TooltipProvider>
        <AddServerDialog
          servers={[catalogServer]}
          open
          onOpenChange={(open) => {
            mocks.onOpenChange(open);
          }}
        />
      </TooltipProvider>,
    );
  }
  it.each(["Selected catalog changed", "Details unavailable"])(
    "blocks before open: %s",
    async (message) => {
      mocks.getServerDetails.mockRejectedValue(new Error(message));
      const { invalidate } = openCatalog();
      await screen.findByText(message);
      expect(invalidate).toHaveBeenCalledWith(
        expect.objectContaining({
          queryKey: ["@gram/client", "mcpRegistries", "listCatalog"],
        }),
      );
      expect(
        screen.queryByRole("button", { name: "Add to Project" }),
      ).toBeNull();
      expect(mocks.startInstall).not.toHaveBeenCalled();
    },
  );
  it("revalidates a source flip while open before accepting installation", async () => {
    mocks.getServerDetails.mockResolvedValue({ remotes: server.remotes });
    openCatalog();
    await screen.findByRole("button", { name: "Add to Project" });
    mocks.getServerDetails.mockRejectedValue(
      new Error("Selected catalog changed"),
    );
    const options = mocks.workflow.mock.calls.at(-1)![0];
    await act(async () => {
      expect(await options.beforeInstall()).toBe(false);
    });
    await screen.findByText("Selected catalog changed");
    expect(mocks.getServerDetails).toHaveBeenCalledTimes(2);
  });
  it("rejects cached endpoints absent from authoritative details", async () => {
    mocks.getServerDetails.mockResolvedValue({ remotes: [] });
    openCatalog();
    await screen.findByText(/Catalog endpoints changed/);
    expect(screen.queryByRole("button", { name: "Add to Project" })).toBeNull();
  });

  it("requires reselection when details change while open", async () => {
    mocks.getServerDetails.mockResolvedValue({ remotes: server.remotes });
    openCatalog();
    await screen.findByRole("button", { name: "Add to Project" });
    mocks.getServerDetails.mockResolvedValue({
      remotes: [
        {
          ...server.remotes[0],
          headers: [{ name: "X-Key", isRequired: true, isSecret: true }],
        },
      ],
    });
    const options = mocks.workflow.mock.calls.at(-1)![0];
    await act(async () => {
      expect(await options.beforeInstall()).toBe(false);
    });
    await screen.findByText(/Catalog details changed/);
  });

  it("does not admit manual URLs through the catalog", async () => {
    renderDialog();
    await screen.findByRole("button", { name: "Add to Project" });
    const options = mocks.workflow.mock.calls.at(-1)![0];
    await act(async () => {
      expect(await options.beforeInstall()).toBe(true);
    });
    expect(mocks.getServerDetails).not.toHaveBeenCalled();
  });
});

describe.each([
  ["Slack", "https://mcp.slack.com/mcp"],
  ["GitHub", "https://api.githubcopilot.com/mcp"],
])("%s catalog setup handoff", (provider, url) => {
  const catalogServer = {
    ...server,
    registrySpecifier: "example/official-mcp",
    title: provider,
    remotes: [
      {
        url,
        transportType: "streamable-http" as const,
      },
    ],
  };
  it("opens the installed server's setup page once from an opted-in catalog install", async () => {
    mocks.workflow.mockReturnValue({
      phase: "complete",
      statuses: [
        {
          key: provider.toLowerCase(),
          name: provider,
          identityMode: "user",
          remoteUrl: url,
          status: "completed",
          mcpServerId: "example-id",
          mcpServerParam: `${provider.toLowerCase()}-installed`,
        },
      ],
      reset: mocks.reset,
    });
    render(
      <TooltipProvider>
        <AddServerDialog
          servers={[catalogServer]}
          open
          openProviderSetup
          onOpenChange={(open) => {
            mocks.onOpenChange(open);
          }}
        />
      </TooltipProvider>,
    );
    await waitFor(() => {
      expect(mocks.navigate).toHaveBeenCalledWith(
        `/acme/projects/default/mcp/${provider.toLowerCase()}-installed/setup`,
      );
    });
    expect(mocks.navigate).toHaveBeenCalledTimes(1);
    expect(mocks.onOpenChange).toHaveBeenCalledWith(false);
  });
  it("does not redirect when catalog setup opt-in is absent", async () => {
    mocks.workflow.mockReturnValue({
      phase: "complete",
      statuses: [
        {
          key: provider.toLowerCase(),
          name: provider,
          identityMode: "user",
          remoteUrl: url,
          status: "completed",
          mcpServerId: "example-id",
          mcpServerParam: `${provider.toLowerCase()}-installed`,
        },
      ],
      reset: mocks.reset,
    });
    render(
      <TooltipProvider>
        <AddServerDialog
          servers={[catalogServer]}
          open
          onOpenChange={(open) => {
            mocks.onOpenChange(open);
          }}
        />
      </TooltipProvider>,
    );
    await waitFor(() => {
      expect(screen.getByText("Added to your project")).toBeDefined();
    });
    expect(mocks.navigate).not.toHaveBeenCalled();
  });
});

it.each([{ headless: true }, { autoStartInstall: true }])(
  "does not redirect automatic/headless callers even with catalog opt-in: %j",
  async (props) => {
    mocks.workflow.mockReturnValue({
      phase: "complete",
      statuses: [
        {
          key: "slack",
          name: "Slack",
          identityMode: "user",
          remoteUrl: "https://mcp.slack.com/mcp",
          status: "completed",
          mcpServerId: "id",
          mcpServerParam: "slack-installed",
        },
      ],
      reset: mocks.reset,
    });
    render(
      <TooltipProvider>
        <AddServerDialog
          servers={[
            {
              ...server,
              remotes: [
                {
                  url: "https://mcp.slack.com/mcp",
                  transportType: "streamable-http",
                },
              ],
            },
          ]}
          open
          openProviderSetup
          {...props}
          onOpenChange={(open) => {
            mocks.onOpenChange(open);
          }}
        />
      </TooltipProvider>,
    );
    await waitFor(() => expect(mocks.workflow).toHaveBeenCalled());
    expect(mocks.navigate).not.toHaveBeenCalled();
  },
);

describe.each(["snowflake", "okta"] as const)(
  "%s server setup handoff",
  (provider) => {
    const snowflake = {
      ...server,
      registrySpecifier:
        provider === "okta"
          ? "com.okta/managed-mcp"
          : "com.snowflake/cortex-mcp",
      title: provider,
      supportsDcr: false,
      remotes: [
        {
          transportType: "streamable-http" as const,
          url:
            provider === "okta"
              ? "https://{yourOktaDomain}/mcp"
              : "https://{account_url}/api/v2/databases/{mcp_database}/schemas/{mcp_schema}/mcp-servers/{mcp_server_name}",
        },
      ],
    };
    function show(
      props: { openProviderSetup?: boolean; attachToGatewayId?: string } = {},
    ) {
      return render(
        <TooltipProvider>
          <AddServerDialog
            servers={[snowflake]}
            open
            openProviderSetup
            {...props}
            onOpenChange={(open) => {
              mocks.onOpenChange(open);
            }}
          />
        </TooltipProvider>,
      );
    }
    it.each([
      {},
      { openProviderSetup: false, attachToGatewayId: "gateway-id" },
    ])(
      "defaults to User Identity without adding connection fields (%j)",
      async (props) => {
        mockConfigureWorkflow(snowflake);
        show(props);
        await screen.findByRole("radio", { name: /User identity/ });
        expect(mocks.workflow.mock.calls.at(-1)![0]).toMatchObject({
          initialConfiguration: { identityMode: "user" },
          accountSetupEnabled: true,
        });
        expect(
          screen.getByRole("radio", { name: /Shared credential/ }),
        ).toBeDefined();
        expect(screen.getByRole("radio", { name: /Manual/ })).toBeDefined();
        expect(
          screen.queryByLabelText(/Public.*hostname|Public Account/),
        ).toBeNull();
        expect(screen.queryByLabelText(/MCP database/)).toBeNull();
        expect(mocks.navigate).not.toHaveBeenCalled();
      },
    );
    it.each([undefined, "gateway-id"])(
      "opens the created server’s Setup page (gateway=%s)",
      async (gateway) => {
        mocks.workflow.mockReturnValue({
          phase: "complete",
          reset: mocks.reset,
          statuses: [
            {
              key: "snowflake",
              name: "Snowflake",
              identityMode: "user",
              remoteUrl: accountSetupUrls[provider],
              status: "failed",
              setupRequired: "Finish Snowflake setup.",
              mcpServerId: "server",
              mcpServerParam: "snowflake-installed",
            },
          ],
        });
        show(
          gateway
            ? { openProviderSetup: false, attachToGatewayId: gateway }
            : {},
        );
        await waitFor(() =>
          expect(mocks.navigate).toHaveBeenCalledWith(
            "/acme/projects/default/mcp/snowflake-installed/setup" +
              (gateway ? "?attachToGateway=gateway-id" : ""),
          ),
        );
        expect(mocks.onOpenChange).toHaveBeenCalledWith(false);
      },
    );
  },
);

describe("AddServerDialog Shadow MCP replacement", () => {
  it("asks nothing when no Shadow MCP server matches", async () => {
    renderDialog();
    await screen.findByRole("button", { name: "Add to Project" });
    expect(screen.queryByText("Replace the Shadow MCP version")).toBeNull();
    expect(mocks.workflow).toHaveBeenLastCalledWith(
      expect.objectContaining({ shadowMCPReplacements: [] }),
    );
  });

  it("replaces a matching Shadow MCP server by default, and adds only when switched off", async () => {
    mockShadowReplacement([shadowCandidate]);
    renderDialog();

    const option = await screen.findByRole("checkbox", {
      name: "Replace the Shadow MCP version of Example Tools",
    });
    expect(option.getAttribute("aria-checked")).toBe("true");
    expect(
      screen.getByText(/4 people use Example Tools directly today/),
    ).toBeDefined();
    expect(mocks.workflow).toHaveBeenLastCalledWith(
      expect.objectContaining({ shadowMCPReplacements: [shadowCandidate] }),
    );

    fireEvent.click(option);
    await waitFor(() =>
      expect(option.getAttribute("aria-checked")).toBe("false"),
    );
    expect(mocks.workflow).toHaveBeenLastCalledWith(
      expect.objectContaining({ shadowMCPReplacements: [] }),
    );

    fireEvent.click(option);
    await waitFor(() =>
      expect(mocks.workflow).toHaveBeenLastCalledWith(
        expect.objectContaining({ shadowMCPReplacements: [shadowCandidate] }),
      ),
    );
  });

  it("asks nothing for an endpoint the admin left out", async () => {
    mockShadowReplacement([
      { ...shadowCandidate, remoteUrl: "https://other.example.test/mcp" },
    ]);
    renderDialog();
    await screen.findByRole("button", { name: "Add to Project" });
    expect(screen.queryByText("Replace the Shadow MCP version")).toBeNull();
  });

  it("waits for the Shadow MCP lookup before adding", async () => {
    mocks.hasScope.mockReturnValue(true);
    mockShadowReplacement([], { isLoading: true });
    renderDialog();
    const add = await screen.findByRole("button", { name: "Add to Project" });
    expect((add as HTMLButtonElement).disabled).toBe(true);
  });

  it("leaves unproxied servers out of the lookup", () => {
    const figma = {
      ...server,
      registrySpecifier: "com.figma.mcp/mcp",
      remotes: [
        {
          url: "https://mcp.figma.com/mcp",
          transportType: "streamable-http" as const,
        },
      ],
    };
    mockConfigureWorkflow(figma);
    renderDialog(figma);
    expect(mocks.shadowReplacement).toHaveBeenLastCalledWith(
      expect.objectContaining({ servers: [] }),
    );
  });

  it("does not look for Shadow MCP servers in a headless install", () => {
    render(
      <AddServerDialog
        servers={[server]}
        open
        headless
        onOpenChange={(open) => {
          mocks.onOpenChange(open);
        }}
      />,
    );
    expect(mocks.shadowReplacement).toHaveBeenLastCalledWith(
      expect.objectContaining({ enabled: false }),
    );
  });
});
