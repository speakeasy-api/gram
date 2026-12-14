import { TooltipProvider } from "@/components/ui/Tooltip";
import type { Plugin } from "@gram/client/models/components/plugin.js";
import type { PublishStatusResult } from "@gram/client/models/components/publishstatusresult.js";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PluginCard } from "./PluginCard";

const { client, navigate } = vi.hoisted(() => ({
  client: {
    plugins: {
      downloadPluginPackage: vi.fn().mockResolvedValue({
        headers: {},
        result: new Uint8Array([0x50, 0x4b]),
      }),
    },
  },
  navigate: vi.fn(),
}));

vi.mock("@/components/card-context-menu", () => ({
  CardContextMenu: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("@/components/ui/Dropdown", () => ({
  DropdownMenu: ({ children }: { children: ReactNode }) => <>{children}</>,
  DropdownMenuContent: ({ children }: { children: ReactNode }) => (
    <div>{children}</div>
  ),
  DropdownMenuItem: ({
    children,
    disabled,
    onClick,
  }: {
    children: ReactNode;
    disabled?: boolean;
    onClick?: () => void;
  }) => (
    <button type="button" disabled={disabled} onClick={onClick}>
      {children}
    </button>
  ),
  DropdownMenuSeparator: () => <hr />,
  DropdownMenuTrigger: ({ children }: { children: ReactNode }) => (
    <>{children}</>
  ),
}));
vi.mock("@/components/icon-dither", () => ({
  useIconDither: () => ({
    canvasRef: { current: null },
    start: () => {},
    stop: () => {},
  }),
}));

vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => client,
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("react-router")>()),
  useNavigate: () => navigate,
}));
vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-uuid", slug: "selected-project" }),
  useSession: () => ({ session: "selected-session" }),
}));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  vi.restoreAllMocks();
});

function plugin(agentPluginsV1Compatible: boolean): Plugin {
  return {
    agentPluginsV1Compatible,
    autoCreated: false,
    autoSyncEnabled: true,
    autoAddServersEnabled: false,
    createdAt: new Date("2026-08-07T00:00:00Z"),
    id: "plugin-id",
    name: "Portable plugin",
    slug: "portable-plugin",
    updatedAt: new Date("2026-08-07T00:00:00Z"),
  };
}

function renderCard(
  agentPluginsV1Compatible: boolean,
  overrides: Partial<Plugin> = {},
  publishStatus?: PublishStatusResult,
): void {
  render(
    <MemoryRouter>
      <TooltipProvider>
        <PluginCard
          plugin={{ ...plugin(agentPluginsV1Compatible), ...overrides }}
          publishStatus={publishStatus}
        />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

describe("PluginCard Agent Plugins actions", () => {
  it("offers the portable ZIP once and requests agent-plugin", async () => {
    vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:card");
    vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    renderCard(true);

    const action = screen.getByRole("button", {
      name: "Download Agent Plugins ZIP",
    });
    fireEvent.click(action);

    await waitFor(() => {
      expect(client.plugins.downloadPluginPackage).toHaveBeenCalledWith({
        pluginId: "plugin-id",
        platform: "agent-plugin",
        gramProject: "selected-project",
        gramSession: "selected-session",
      });
    });
    expect(screen.getAllByText("Download Agent Plugins ZIP")).toHaveLength(1);
    const status = screen.getByRole("img", {
      name: "Agent Plugin standard compatible",
    });
    fireEvent.keyDown(status, { key: "Enter" });
    fireEvent.keyDown(status, { key: " " });
    expect(navigate).not.toHaveBeenCalled();
    fireEvent.focus(status);
    const tooltip = await screen.findByRole("tooltip");
    expect(tooltip.textContent).toBe(
      "Agent Plugin standard compatible. Additional harnesses can use this plugin: https://agent-plugins.org/compatible-clients",
    );
  });

  it("shows neutral compatibility status while retaining native downloads", async () => {
    renderCard(false);

    expect(screen.queryByText("Download Agent Plugins ZIP")).toBeNull();
    for (const platform of ["Claude", "Cursor", "Codex"]) {
      const action = screen.getByRole("button", {
        name: `Download as zip — ${platform}`,
      });
      expect(action).toBeTruthy();
      expect((action as HTMLButtonElement).disabled).toBe(false);
    }

    const status = screen.getByLabelText(
      "Not Agent Plugin standard compatible",
    );
    fireEvent.focus(status);
    const tooltip = await screen.findByRole("tooltip");
    expect(tooltip.textContent).toBe(
      "Not Agent Plugin standard compatible. Plugin works normally in our supported harnesses.",
    );
  });
});

describe("PluginCard auto sync", () => {
  it("marks a plugin whose auto sync is off", () => {
    renderCard(true, { autoSyncEnabled: false });
    expect(screen.getByText("Auto sync off")).toBeTruthy();
  });

  it("stays quiet while auto sync is on", () => {
    renderCard(true);
    expect(screen.queryByText("Auto sync off")).toBeNull();
  });
});

describe("PluginCard sync status", () => {
  // Another plugin, whose auto sync is off, holds a change: the project is
  // not up to date, but this plugin is.
  const heldElsewhere: PublishStatusResult = {
    configured: true,
    observabilityPublished: false,
    connected: true,
    upToDate: false,
    automaticSyncPending: false,
    plugins: [
      { slug: "portable-plugin", upToDate: true, awaitingManualSync: false },
      { slug: "paused-plugin", upToDate: false, awaitingManualSync: true },
    ],
  };

  it("stays quiet when only another plugin needs syncing", () => {
    renderCard(true, {}, heldElsewhere);
    expect(screen.queryByText("Needs syncing")).toBeNull();
  });

  it("marks the plugin whose own package needs syncing", () => {
    renderCard(
      true,
      { slug: "paused-plugin", autoSyncEnabled: false },
      heldElsewhere,
    );
    expect(screen.getByText("Needs syncing")).toBeTruthy();
  });

  it("falls back to the project's status without per-plugin entries", () => {
    renderCard(
      true,
      {},
      {
        configured: true,
        observabilityPublished: false,
        connected: true,
        upToDate: false,
      },
    );
    expect(screen.getByText("Needs syncing")).toBeTruthy();
  });
});
