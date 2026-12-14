import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PluginStatusBanner } from "./PluginStatusBanner";

const state = vi.hoisted(() => ({
  connected: true,
  configurationWriteAllowed: false,
  supportSession: false,
  add: vi.fn(),
  remove: vi.fn(),
  publish: vi.fn(),
  invalidatePlugins: vi.fn(),
  invalidatePublishStatus: vi.fn(),
  toastError: vi.fn(),
  toastSuccess: vi.fn(),
}));

vi.mock("@/hooks/useIsSupportSession", () => ({
  useIsSupportSession: () => state.supportSession,
}));
vi.mock("@/hooks/usePluginWriteAccess", () => ({
  usePluginWriteAccess: () => true,
}));
vi.mock("@/pages/plugins/usePluginQueryScope", () => ({
  usePluginQueryScope: () => ({}),
}));
vi.mock("@/routes", () => ({
  useRoutes: () => ({ plugins: { Link: () => null } }),
}));
vi.mock("@tanstack/react-query", async (original) => ({
  ...(await original<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock("@gram/client/react-query/plugins", () => ({
  invalidateAllPlugins: state.invalidatePlugins,
  usePlugins: () => ({
    data: {
      plugins: [
        {
          id: "p1",
          name: "Alpha",
          servers: [{ id: "e1", mcpServerId: "server-a" }],
        },
        { id: "p2", name: "Beta", servers: [] },
      ],
    },
  }),
}));
vi.mock("@gram/client/react-query/publishStatus", () => ({
  invalidateAllPublishStatus: state.invalidatePublishStatus,
  usePublishStatus: () => ({
    data: {
      connected: state.connected,
      configurationWriteAllowed: state.configurationWriteAllowed,
      ...(state.connected ? { repoOwner: "acme", repoName: "plugins" } : {}),
    },
    isError: false,
  }),
}));
vi.mock("@gram/client/react-query/addPluginServer", () => ({
  useAddPluginServerMutation: () => ({
    mutateAsync: state.add,
    isPending: false,
  }),
}));
vi.mock("@gram/client/react-query/removePluginServer", () => ({
  useRemovePluginServerMutation: () => ({
    mutateAsync: state.remove,
    isPending: false,
  }),
}));
vi.mock("@gram/client/react-query/publishPlugins", () => ({
  usePublishPluginsMutation: () => ({
    mutateAsync: state.publish,
    isPending: false,
  }),
}));
vi.mock("sonner", () => ({
  toast: Object.assign(vi.fn(), {
    error: state.toastError,
    success: state.toastSuccess,
  }),
}));

afterEach(() => {
  cleanup();
  state.connected = true;
  state.configurationWriteAllowed = false;
  state.supportSession = false;
  vi.resetAllMocks();
});

const server = {
  kind: "mcp-server" as const,
  id: "server-a",
  slug: "server-a",
  name: "Server",
};

describe("PluginStatusBanner save", () => {
  it("shows membership without editing for support sessions with a connected marketplace", () => {
    state.supportSession = true;
    render(<PluginStatusBanner server={server} />);
    expect(screen.getByText("In 1 plugin")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Plugins" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Update" })).toBeNull();
  });

  it("saves local membership without publishing for support sessions in disconnected projects", async () => {
    state.supportSession = true;
    state.connected = false;
    state.configurationWriteAllowed = true;
    state.add.mockResolvedValue(undefined);
    render(<PluginStatusBanner server={server} />);
    fireEvent.click(screen.getByRole("button", { name: "Plugins" }));
    fireEvent.click(screen.getAllByRole("checkbox")[1]!);
    await act(async () =>
      fireEvent.click(screen.getByRole("button", { name: "Save changes" })),
    );
    expect(state.add).toHaveBeenCalledOnce();
    expect(state.publish).not.toHaveBeenCalled();
  });

  it("waits for every membership write, reports one failure, skips publishing, then refreshes", async () => {
    let finishAdd: () => void = () => {};
    state.add.mockReturnValue(
      new Promise<void>((resolve) => {
        finishAdd = resolve;
      }),
    );
    state.remove.mockRejectedValue(
      Object.assign(new Error("This server can't be removed right now."), {
        statusCode: 409,
      }),
    );

    render(<PluginStatusBanner server={server} />);
    fireEvent.click(screen.getByRole("button", { name: "Plugins" }));
    const [alpha, beta] = screen.getAllByRole("checkbox");
    fireEvent.click(alpha!);
    fireEvent.click(beta!);
    fireEvent.click(screen.getByRole("button", { name: "Update" }));

    await act(async () => {});
    expect(state.remove).toHaveBeenCalledTimes(1);
    expect(state.invalidatePlugins).not.toHaveBeenCalled();
    expect(state.toastError).not.toHaveBeenCalled();

    await act(async () => {
      finishAdd();
    });
    expect(state.toastError).toHaveBeenCalledTimes(1);
    expect(state.toastError).toHaveBeenCalledWith(
      "This server can't be removed right now.",
    );
    expect(state.publish).not.toHaveBeenCalled();
    expect(state.invalidatePlugins).toHaveBeenCalledTimes(1);
    expect(state.invalidatePublishStatus).toHaveBeenCalledTimes(1);
  });

  it("blocks a second save until the refresh after a refused publish lands", async () => {
    state.add.mockResolvedValue(undefined);
    state.publish.mockRejectedValue(
      Object.assign(new Error("Plugin packages can't include server."), {
        statusCode: 412,
      }),
    );
    let finishRefresh: () => void = () => {};
    state.invalidatePlugins.mockReturnValue(
      new Promise<void>((resolve) => {
        finishRefresh = resolve;
      }),
    );

    render(<PluginStatusBanner server={server} />);
    fireEvent.click(screen.getByRole("button", { name: "Plugins" }));
    fireEvent.click(screen.getAllByRole("checkbox")[1]!);
    fireEvent.click(screen.getByRole("button", { name: "Update" }));
    await act(async () => {});

    expect(state.toastError).toHaveBeenCalledTimes(1);
    const button = screen.getByRole("button", { name: "Publishing" });
    expect((button as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(button);
    await act(async () => {});
    expect(state.add).toHaveBeenCalledTimes(1);

    await act(async () => {
      finishRefresh();
    });
    expect(screen.getByRole("button", { name: "Update" })).toBeTruthy();
    expect(state.add).toHaveBeenCalledTimes(1);
  });
});
