import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes, useNavigate } from "react-router";
import type { ReactNode } from "react";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import PluginDetail from "./PluginDetail";
// The request button looks up the viewer's pending access requests when the
// rollout is on.
vi.mock("@gram/client/react-query/accessRequests.js", () => ({
  useAccessRequests: () => ({
    data: { requests: [] },
    refetch: () => Promise.resolve(),
  }),
}));
vi.mock("@gram/client/react-query/requestAccess", () => ({
  useRequestAccessMutation: () => ({ mutateAsync: vi.fn() }),
}));

const state = vi.hoisted(() => ({
  loading: false,
  orgRead: false,
  pluginWrite: false,
  orgAdmin: false,
  canReadServers: false,
  supportSession: false,
  connected: true,
  configurationWriteAllowed: false,
}));
vi.mock("@/hooks/usePluginWriteAccess", () => ({
  usePluginWriteAccess: () => state.orgAdmin || state.pluginWrite,
}));
const features = vi.hoisted(() => vi.fn(() => ({})));
const publish = vi.hoisted(() => vi.fn());
const publishFailure = vi.hoisted(() => ({ error: undefined as unknown }));
const REFUSAL =
  'Plugin packages can\'t include server "Bad API" in plugin "Example plugin": it has no public address.';

const update = vi.hoisted(() => vi.fn());
// Runs after each update mutate with the hook's options, so a test can play the
// server's answer back through onSuccess or onError.
const updateOutcome = vi.hoisted(() =>
  vi.fn<
    (
      options: {
        onSuccess?: (data: unknown) => void;
        onError?: (error: unknown) => void;
      },
      variables: unknown,
    ) => void
  >(),
);
const remove = vi.hoisted(() => vi.fn());
const deletion = vi.hoisted(() => ({
  success: undefined as (() => Promise<void>) | undefined,
  invalidate: vi.fn(),
}));
const adminQuery = vi.hoisted(() => vi.fn());
const toastSuccess = vi.hoisted(() => vi.fn());
const toastError = vi.hoisted(() => vi.fn());
vi.mock("sonner", () => ({
  toast: Object.assign(vi.fn(), { success: toastSuccess, error: toastError }),
}));
vi.mock("@/hooks/useScopeCatalogue", () => ({
  useScopeCatalogue: () => ({
    catalogue: new Map(),
    tasks: [],
    isLoading: false,
    isError: false,
    refetch: () => {},
  }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    isLoading: state.loading,
    hasAnyScope: () => false,
    hasScope: (scope: string) =>
      (scope === "org:read" && state.orgRead) ||
      (scope === "org:admin" && state.orgAdmin),
  }),
}));
vi.mock("./PluginDistributionDetail", () => ({
  PluginDistributionDetail: () => <div>Distribution-only skills</div>,
}));
vi.mock("@gram/client/react-query/plugin", () => ({
  usePluginSuspense: adminQuery,
  invalidateAllPlugin: deletion.invalidate,
}));

const assignments = vi.hoisted(() => ({
  roles: vi.fn(() => ({})),
  members: vi.fn(() => ({})),
  audiences: vi.fn(() => ({})),
}));
vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({
    session: "session-a",
    organizationOverride: state.supportSession,
  }),
  useOrganization: () => ({ id: "org-a" }),
  useProject: () => ({ id: "project-a", slug: "project-a" }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({}),
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project-a" }),
}));
vi.mock("@/components/command-palette/recentlyVisited", () => ({
  useRecentLabelOverride: () => {},
}));
vi.mock("@/components/page-layout", async () => {
  // Not importOriginal: loading the real page-layout here hands RequireScope
  // (imported back through the page header) the real Page instead of this mock.
  const { Toolbar } = await import("@/components/ui/Toolbar");
  const Container = ({ children }: { children: ReactNode }) => (
    <div>{children}</div>
  );
  return {
    Page: Object.assign(Container, {
      Toolbar,
      Header: Object.assign(Container, { Breadcrumbs: () => null }),
      Body: Container,
    }),
    useInPageFrame: () => true,
  };
});
vi.mock("./use-plugin-assignments-visible", () => ({
  usePluginAssignmentsVisible: () => true,
}));
const serverData = vi.hoisted(() => ({
  toolsets: undefined as unknown,
  mcpServers: undefined as unknown,
  mcpEndpoints: undefined as unknown,
}));
vi.mock("./usePluginServerQueries", () => ({
  usePluginServerQueries: () => ({
    canReadServers: state.canReadServers,
    toolsetsQuery: { data: serverData.toolsets },
    serversQuery: { data: serverData.mcpServers },
    endpointsQuery: { data: serverData.mcpEndpoints },
  }),
}));
vi.mock("@/components/sources/SourceCard", () => ({
  SourceMcpIcon: () => null,
}));
vi.mock("@gram/client/react-query/roles", () => ({
  useRoles: assignments.roles,
}));
vi.mock("@gram/client/react-query/members", () => ({
  useMembers: assignments.members,
}));
vi.mock("@gram/client/react-query/audiences", () => ({
  useAudiences: assignments.audiences,
}));
vi.mock("@gram/client/react-query/syncedAgentUsers.js", () => ({
  useSyncedAgentUsers: () => ({}),
}));
vi.mock("@gram/client/react-query/productFeatures.js", () => ({
  useProductFeatures: features,
}));
vi.mock("@gram/client/react-query/publishStatus", () => ({
  invalidateAllPublishStatus: vi.fn(),
  usePublishStatus: () => ({
    data: {
      connected: state.connected,
      configured: true,
      configurationWriteAllowed: state.configurationWriteAllowed,
    },
  }),
}));
vi.mock("@gram/client/react-query/publishPlugins", () => ({
  usePublishPluginsMutation: (options?: {
    onError?: (error: unknown) => void;
  }) => ({
    mutate: (variables: unknown) => {
      publish(variables);
      if (publishFailure.error !== undefined)
        options?.onError?.(publishFailure.error);
    },
  }),
}));
vi.mock("@gram/client/react-query/updatePlugin", () => ({
  useUpdatePluginMutation: (options: {
    onSuccess?: (data: unknown) => void;
    onError?: (error: unknown) => void;
  }) => ({
    mutate: (variables: unknown) => {
      update(variables);
      updateOutcome(options, variables);
    },
  }),
}));
vi.mock("@gram/client/react-query/deletePlugin", () => ({
  useDeletePluginMutation: (options: { onSuccess: () => Promise<void> }) => {
    deletion.success = options.onSuccess;
    return { mutate: remove };
  },
}));
const addServer = vi.hoisted(() => vi.fn());
vi.mock("@gram/client/react-query/addPluginServer", () => ({
  useAddPluginServerMutation: () => ({ mutateAsync: addServer }),
}));
vi.mock("@gram/client/react-query/removePluginServer", () => ({
  useRemovePluginServerMutation: () => ({ mutate: vi.fn() }),
}));
const hostedServer = {
  id: "server-a",
  displayName: "Example server",
  toolsetId: "toolset-a",
  mcpServerId: "toolset-a",
  createdAt: new Date(),
};
const autoSyncRefusal =
  "This plugin has changes that haven't been synced yet. Sync changes first, then turn off auto sync.";
function updateError(status: number, message: string): GramError {
  return new GramError(message, {
    response: new Response(null, { status }),
    request: new Request("https://app.getgram.ai/rpc/plugins.update"),
    body: "",
  });
}
// Moves to another plugin while PluginDetail stays mounted, as following a link
// from one plugin to another does.
function OpenPlugin({ id }: { id: string }) {
  const navigate = useNavigate();
  return (
    <button
      type="button"
      onClick={() =>
        void navigate(`/org/projects/project-a/plugins/${id}/settings`)
      }
    >
      Open {id}
    </button>
  );
}
function renderAdmin(
  section = "overview",
  servers: object[] = [hostedServer],
  plugin: object = {},
  outside?: ReactNode,
) {
  adminQuery.mockReturnValue({
    data: {
      name: "Example plugin",
      slug: "example-plugin",
      servers,
      ...plugin,
    },
  });
  return render(
    <TooltipProvider>
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter
          initialEntries={[
            `/org/projects/project-a/plugins/plugin-a/${section}`,
          ]}
        >
          {outside}
          <Routes>
            <Route
              path="/org/projects/project-a/plugins"
              element={<h1>Plugins</h1>}
            />
            <Route
              path="/org/projects/project-a/plugins/:pluginId/:section"
              element={<PluginDetail />}
            />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </TooltipProvider>,
  );
}
afterEach(cleanup);
beforeEach(() => {
  state.loading = false;
  state.orgRead = false;
  state.pluginWrite = false;
  state.orgAdmin = false;
  state.canReadServers = false;
  state.supportSession = false;
  state.connected = true;
  state.configurationWriteAllowed = false;
  serverData.toolsets = undefined;
  serverData.mcpServers = undefined;
  serverData.mcpEndpoints = undefined;
  vi.clearAllMocks();
  adminQuery.mockClear();
  publishFailure.error = undefined;
});

vi.mock("@gram/client/react-query/plugins", () => ({
  invalidateAllPlugins: vi.fn(),
}));
describe("plugin detail permission boundary", () => {
  it.each([
    { connected: true, writeAllowed: false },
    { connected: false, writeAllowed: false },
    { connected: false, writeAllowed: true },
  ])(
    "uses marketplace write eligibility independently of connection readiness (%j)",
    ({ connected, writeAllowed }) => {
      state.pluginWrite = true;
      state.supportSession = true;
      state.connected = connected;
      state.configurationWriteAllowed = writeAllowed;
      renderAdmin("settings", [hostedServer], { autoSyncEnabled: false });
      expect(screen.getByText("Plugin details")).toBeTruthy();
      expect(
        screen.getByRole<HTMLButtonElement>("button", { name: "Edit details" })
          .disabled,
      ).toBe(!writeAllowed);
      expect(
        screen.getByRole<HTMLButtonElement>("button", { name: "Delete plugin" })
          .disabled,
      ).toBe(!writeAllowed);
    },
  );

  it("confirms a disconnected support edit without offering to publish", () => {
    state.pluginWrite = true;
    state.supportSession = true;
    state.connected = false;
    state.configurationWriteAllowed = true;
    renderAdmin("settings", [hostedServer]);

    fireEvent.click(screen.getByRole("button", { name: "Edit details" }));
    updateOutcome.mockImplementationOnce((options) => options.onSuccess?.({}));
    fireEvent.submit(screen.getByLabelText("Name").closest("form")!);

    expect(toastSuccess).toHaveBeenCalledWith("Plugin updated");
    expect(publish).not.toHaveBeenCalled();
  });

  it("does not refetch the deleted plugin before navigation", async () => {
    state.pluginWrite = true;
    renderAdmin("settings");
    await act(async () => {
      await deletion.success!();
    });
    expect(deletion.invalidate).toHaveBeenCalledWith(expect.any(QueryClient), {
      refetchType: "none",
    });
    // A connected marketplace republishes on its own, so the toast must not
    // ask for a manual publish.
    expect(toastSuccess).toHaveBeenCalledWith("Plugin deleted", {
      description: "Changes sync to your marketplace automatically.",
    });
    expect(publish).not.toHaveBeenCalled();
  });
  it("allows writer-only edit and delete actions", () => {
    state.pluginWrite = true;
    renderAdmin("settings");
    fireEvent.click(screen.getByRole("button", { name: "Edit details" }));
    fireEvent.change(screen.getByLabelText("Name"), {
      target: { value: "Renamed plugin" },
    });
    fireEvent.submit(screen.getByLabelText("Name").closest("form")!);
    expect(update).toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Delete plugin" }));
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(remove).toHaveBeenCalled();
    for (const query of Object.values(assignments))
      expect(query).not.toHaveBeenCalled();
  });
  it("turns auto sync off from settings and shows the server's refusal", () => {
    state.pluginWrite = true;
    renderAdmin("settings", [hostedServer], { autoSyncEnabled: true });
    const toggle = screen.getByRole("switch", {
      name: "Sync changes automatically",
    });
    expect(toggle.getAttribute("aria-checked")).toBe("true");

    updateOutcome.mockImplementationOnce((options) =>
      options.onError?.(updateError(412, autoSyncRefusal)),
    );
    fireEvent.click(toggle);
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        request: {
          updatePluginForm: expect.objectContaining({
            id: "plugin-a",
            name: "Example plugin",
            slug: "example-plugin",
            autoSyncEnabled: false,
          }),
        },
      }),
    );
    expect(screen.getByText(autoSyncRefusal)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Sync changes" }));
    expect(publish).toHaveBeenCalled();
  });
  it("turns automatic MCP servers on from settings, changing nothing else", () => {
    state.pluginWrite = true;
    renderAdmin("settings", [hostedServer], { autoAddServersEnabled: false });
    const toggle = screen.getByRole("switch", {
      name: "Add MCP servers automatically",
    });
    expect(toggle.getAttribute("aria-checked")).toBe("false");

    fireEvent.click(toggle);
    expect(update).toHaveBeenCalledWith(
      expect.objectContaining({
        request: {
          updatePluginForm: {
            id: "plugin-a",
            name: "Example plugin",
            slug: "example-plugin",
            description: undefined,
            autoAddServersEnabled: true,
          },
        },
      }),
    );
  });
  // A failure that isn't the 412 for changes waiting to sync is a toast, with
  // no Sync changes beside the switch: a server fault, or a 400 a sync can't
  // fix such as packages that share a directory. handleError logs a 4xx as a
  // warning and anything else as an error.
  it.each([
    [503, "service unavailable", "error"],
    [400, "This plugin's packages share a directory.", "warn"],
  ] as const)(
    "toasts a %i from the auto sync switch without offering a sync",
    (status, message, logged) => {
      state.pluginWrite = true;
      const consoleLog = vi.spyOn(console, logged).mockImplementation(() => {});
      renderAdmin("settings", [hostedServer], { autoSyncEnabled: true });
      updateOutcome.mockImplementationOnce((options) =>
        options.onError?.(updateError(status, message)),
      );
      fireEvent.click(
        screen.getByRole("switch", { name: "Sync changes automatically" }),
      );
      expect(toastError).toHaveBeenCalled();
      expect(consoleLog).toHaveBeenCalled();
      expect(screen.queryByText(message)).toBeNull();
      expect(screen.queryByRole("button", { name: "Sync changes" })).toBeNull();
      consoleLog.mockRestore();
    },
  );
  it("drops an auto sync refusal when moving to another plugin", () => {
    state.pluginWrite = true;
    renderAdmin(
      "settings",
      [hostedServer],
      { autoSyncEnabled: true },
      <OpenPlugin id="plugin-b" />,
    );
    updateOutcome.mockImplementationOnce((options) =>
      options.onError?.(updateError(412, autoSyncRefusal)),
    );
    fireEvent.click(
      screen.getByRole("switch", { name: "Sync changes automatically" }),
    );
    expect(screen.getByText(autoSyncRefusal)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Open plugin-b" }));
    expect(screen.queryByText(autoSyncRefusal)).toBeNull();
  });
  it("says a paused plugin's changes wait for Sync changes", () => {
    state.pluginWrite = true;
    renderAdmin("settings", [hostedServer], { autoSyncEnabled: false });
    expect(
      screen
        .getByRole("switch", { name: "Sync changes automatically" })
        .getAttribute("aria-checked"),
    ).toBe("false");

    fireEvent.click(screen.getByRole("button", { name: "Edit details" }));
    expect(screen.getByLabelText("Slug").hasAttribute("readonly")).toBe(true);
    updateOutcome.mockImplementationOnce((options) => options.onSuccess?.({}));
    fireEvent.submit(screen.getByLabelText("Name").closest("form")!);
    expect(toastSuccess).toHaveBeenCalledWith("Plugin updated", {
      description:
        "Auto sync is off for this plugin, so changes publish when someone clicks Sync changes.",
    });
  });
  it("mounts only distribution UI without org:read", () => {
    render(<PluginDetail />);
    expect(screen.getByText("Distribution-only skills")).toBeTruthy();
    expect(adminQuery).not.toHaveBeenCalled();
    expect(screen.queryByText("Publish now")).toBeNull();
  });

  it("does not mount either query tree until grants are loaded", () => {
    state.loading = true;
    render(<PluginDetail />);
    expect(screen.getByRole("status", { name: "Loading" })).toBeTruthy();
    expect(adminQuery).not.toHaveBeenCalled();
  });
  it("mounts admin detail but not assignment queries for org readers", () => {
    state.orgRead = true;
    renderAdmin();
    expect(adminQuery).toHaveBeenCalledWith({
      id: "plugin-a",
      gramProject: "project-a",
      gramSession: "session-a",
    });
    expect(screen.getByText("Example server")).toBeTruthy();
    expect(screen.getByText("Server metadata unavailable")).toBeTruthy();
    for (const query of Object.values(assignments))
      expect(query).not.toHaveBeenCalled();
  });
  it("allows plugin writers to manage references without assignment queries", () => {
    state.pluginWrite = true;
    state.canReadServers = true;
    renderAdmin();
    expect(screen.getByRole("button", { name: "Add Server" })).toBeTruthy();
    for (const query of Object.values(assignments))
      expect(query).not.toHaveBeenCalled();
  });
  it("adds several servers at once and reports each failure on its row", async () => {
    state.pluginWrite = true;
    state.canReadServers = true;
    serverData.toolsets = {
      toolsets: [
        {
          id: "toolset-a",
          name: "Already added",
          slug: "already-added",
          tools: [],
        },
        {
          id: "toolset-b",
          name: "Billing",
          slug: "billing",
          mcpEnabled: true,
          mcpSlug: "billing",
          tools: [],
        },
        {
          id: "toolset-c",
          name: "Payroll",
          slug: "payroll",
          mcpEnabled: false,
          tools: [],
        },
        {
          id: "toolset-d",
          name: "Expenses",
          slug: "expenses",
          mcpEnabled: true,
          tools: [],
        },
        {
          id: "toolset-e",
          name: "Ledger",
          slug: "ledger",
          mcpEnabled: true,
          mcpSlug: "ledger",
          tools: [],
        },
      ],
    };
    serverData.mcpServers = {
      mcpServers: [
        // Billing's canonical MCP server; Ledger has none.
        {
          id: "toolset-b",
          name: "Billing",
          slug: "billing",
          toolsetId: "toolset-b",
          visibility: "private",
        },
        {
          id: "remote-a",
          name: "Linear",
          slug: "linear",
          remoteMcpServerId: "r-a",
          visibility: "private",
        },
        {
          id: "remote-b",
          name: "Notion",
          slug: "notion",
          remoteMcpServerId: "r-b",
          visibility: "private",
        },
      ],
    };
    serverData.mcpEndpoints = {
      mcpEndpoints: [{ mcpServerId: "remote-a" }, { mcpServerId: "remote-b" }],
    };
    addServer.mockImplementation(
      async (args: {
        request: { addPluginServerForm: { mcpServerId?: string } };
      }) => {
        if (args.request.addPluginServerForm.mcpServerId === "remote-b")
          throw new Error("Server is not reachable");
      },
    );
    renderAdmin();
    fireEvent.click(screen.getByRole("button", { name: "Add Server" }));
    // Servers already in the plugin are not offered.
    expect(
      screen.queryByRole("checkbox", { name: "Already added" }),
    ).toBeNull();
    // The backend refuses hosted servers with MCP off, so they can't be picked.
    expect(
      (screen.getByRole("checkbox", { name: "Payroll" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(screen.getByRole("img", { name: "MCP off" })).toBeTruthy();
    expect(screen.getByRole("img", { name: "No MCP address" })).toBeTruthy();
    expect(
      screen.getByText(
        "Set an MCP address for this server before adding it to a plugin.",
      ),
    ).toBeTruthy();
    // A hosted toolset without a canonical MCP server is rejected by the API too.
    expect(
      (screen.getByRole("checkbox", { name: "Ledger" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    expect(screen.getByRole("img", { name: "No MCP server" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Select all" }));
    await act(async () => {
      fireEvent.click(
        screen.getByRole("button", { name: "Add selected servers" }),
      );
    });
    expect(addServer).toHaveBeenCalledTimes(3);
    expect(
      addServer.mock.calls.map(
        ([args]) =>
          (
            args as {
              request: {
                addPluginServerForm: {
                  toolsetId?: string;
                  mcpServerId?: string;
                };
              };
            }
          ).request.addPluginServerForm,
      ),
    ).toEqual([
      expect.objectContaining({
        toolsetId: "toolset-b",
        displayName: "Billing",
      }),
      expect.objectContaining({
        mcpServerId: "remote-a",
        displayName: "Linear",
      }),
      expect.objectContaining({
        mcpServerId: "remote-b",
        displayName: "Notion",
      }),
    ]);
    expect(screen.getByText("Notion: Server is not reachable")).toBeTruthy();
    expect(
      (
        screen.getByRole("checkbox", { name: "Notion" }) as HTMLElement
      ).getAttribute("data-state"),
    ).toBe("checked");
  });
  it.each(["overview", "servers", "skills", "assignments", "settings"])(
    "loads writer-only %s without assignment queries",
    (section) => {
      state.pluginWrite = true;
      renderAdmin(section);
      if (section === "overview" || section === "servers") {
        expect(
          screen
            .getByRole("link", { name: "Overview" })
            .getAttribute("aria-current"),
        ).toBe("page");
        expect(screen.getByText("Example server")).toBeTruthy();
      }
      // Writers get Settings; Assignments stays with org admins.
      expect(screen.getByRole("link", { name: "Settings" })).toBeTruthy();
      expect(screen.queryByRole("link", { name: "Assignments" })).toBeNull();
      expect(adminQuery).toHaveBeenCalled();
      expect(features).not.toHaveBeenCalled();
      expect(screen.queryByText("Distribution-only skills")).toBeNull();
      for (const query of Object.values(assignments))
        expect(query).not.toHaveBeenCalled();
    },
  );
  it("allows publishing with plugin write without granting admin queries", () => {
    state.pluginWrite = true;
    renderAdmin("overview");
    fireEvent.click(screen.getByRole("button", { name: "Sync" }));
    expect(publish).toHaveBeenCalledWith({
      security: { sessionHeaderGramSession: "" },
      request: { publishPluginsRequestBody: { githubUsernames: [] } },
    });
    for (const query of Object.values(assignments))
      expect(query).not.toHaveBeenCalled();
  });
  it.each([
    [
      "the server's refusal",
      Object.assign(new Error(REFUSAL), { statusCode: 412 }),
      REFUSAL,
    ],
    [
      "the generic text without a message",
      new TypeError(""),
      "Failed to publish plugins to GitHub",
    ],
  ])("toasts %s once when Sync fails", (_name, error, expected) => {
    state.pluginWrite = true;
    publishFailure.error = error;
    renderAdmin("overview");
    fireEvent.click(screen.getByRole("button", { name: "Sync" }));
    expect(toastError).toHaveBeenCalledTimes(1);
    expect(toastError).toHaveBeenCalledWith(expected);
  });
  it("does not offer MCP discovery to plugin-only writers", () => {
    state.pluginWrite = true;
    renderAdmin();
    expect(screen.queryByRole("button", { name: "Add Server" })).toBeNull();
  });
  it("hides publishing from read-only full-editor users", () => {
    state.orgRead = true;
    renderAdmin("overview");
    expect(screen.queryByRole("button", { name: "Sync" })).toBeNull();
    expect(publish).not.toHaveBeenCalled();
  });
  it("retains assignment queries for org admins", () => {
    state.orgRead = true;
    state.orgAdmin = true;
    renderAdmin();
    expect(adminQuery).toHaveBeenCalled();
    for (const query of Object.values(assignments))
      expect(query).toHaveBeenCalled();
  });
  it("labels gateway-backed members as gateways", () => {
    state.orgRead = true;
    state.canReadServers = true;
    renderAdmin("overview", [
      {
        id: "server-g",
        displayName: "Example gateway",
        metaMcpServerId: "gateway-a",
        createdAt: new Date(),
      },
    ]);
    expect(screen.getByText("Gateway")).toBeTruthy();
    expect(screen.queryByText("Remote MCP")).toBeNull();
  });
});

vi.mock("@/components/sources/SourceCard", () => ({
  SourceMcpIcon: () => null,
}));

// Exercise the separate manage callback even when captured before its dialog opens.
const collaborators = vi.hoisted(() => ({
  submit: undefined as ((users: string[]) => void) | undefined,
}));
vi.mock("./PublishDialog", () => ({
  PublishDialog: ({
    mode,
    onPublish,
  }: {
    mode?: string;
    onPublish: (users: string[]) => void;
  }) => {
    if (mode === "manage") collaborators.submit = onPublish;
    return null;
  },
}));
it("adds collaborators without releasing paused drafts", () => {
  state.pluginWrite = true;
  renderAdmin("overview");
  expect(collaborators.submit).toBeDefined();
  act(() => collaborators.submit?.(["example-user"]));
  expect(publish).toHaveBeenCalledExactlyOnceWith({
    security: { sessionHeaderGramSession: "" },
    request: {
      publishPluginsRequestBody: {
        githubUsernames: ["example-user"],
        includePausedPlugins: false,
      },
    },
  });
});
