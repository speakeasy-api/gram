import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { InstrumentAgentsStep } from "./instrument-agents-step";

const publication = vi.hoisted(() => ({
  update: vi.fn(),
  publish: vi.fn(),
  refetchStatus: vi.fn(),
  listeners: new Set<() => void>(),
  status: { connected: false, observabilityPublished: false },
}));
vi.mock("@tanstack/react-query", () => ({ useQueryClient: () => ({}) }));
vi.mock("@gram/client/react-query/updateMarketplaceSettings", () => ({
  useUpdateMarketplaceSettingsMutation: () => ({
    mutateAsync: publication.update,
  }),
}));
vi.mock("@gram/client/react-query/marketplaceSettings", () => ({
  invalidateAllMarketplaceSettings: vi.fn(),
}));
vi.mock("@gram/client/react-query/publishPlugins", () => ({
  usePublishPluginsMutation: () => ({ mutateAsync: publication.publish }),
}));
vi.mock("@gram/client/react-query/publishStatus", async () => {
  const { useSyncExternalStore } = await import("react");
  return {
    invalidateAllPublishStatus: vi.fn(),
    usePublishStatus: () => ({
      data: useSyncExternalStore(
        (listener) => {
          publication.listeners.add(listener);
          return () => {
            publication.listeners.delete(listener);
          };
        },
        () => publication.status,
      ),
      refetch: async (options: unknown) => {
        const result = await publication.refetchStatus(options);
        publication.status = { ...publication.status, ...result.data };
        for (const listener of publication.listeners) listener();
        return result;
      },
    }),
  };
});

vi.mock("@/pages/device-agent/device-agent-setup", () => ({
  DeviceAgentOsPicker: ({
    value,
    onChange,
  }: {
    value: string;
    onChange: (os: string) => void;
  }) => (
    <div>
      {["macos", "windows", "linux"].map((os) => (
        <button
          key={os}
          aria-pressed={os === value}
          onClick={() => onChange(os)}
        >
          {os}
        </button>
      ))}
    </div>
  ),
  DeviceAgentInstallStep: ({ os }: { os: string }) => (
    <div>Installer for {os}</div>
  ),
}));
vi.mock("../enable-logging-section", () => ({
  EnableLoggingSection: () => null,
}));
vi.mock("../marketplace-section", () => ({
  MarketplaceSection: () => null,
}));
vi.mock("../confirm-traffic-section", () => ({
  ConfirmTrafficSection: () => null,
}));
vi.mock("../mdm-rollout-table", () => ({
  MdmRolloutTable: () => <div>MDM rollout table</div>,
}));
vi.mock("../mdm-rollout-requirements", () => ({
  MdmRolloutRequirements: () => <div>MDM rollout requirements</div>,
}));

afterEach(cleanup);
beforeEach(() => {
  publication.status = { connected: false, observabilityPublished: false };
  publication.refetchStatus.mockReset().mockResolvedValue({
    data: { observabilityPublished: true },
    isError: false,
  });
  publication.update.mockReset().mockResolvedValue({ republished: true });
  publication.publish
    .mockReset()
    .mockResolvedValue({ repoUrl: "https://example.com/marketplace" });
});

describe("InstrumentAgentsStep", () => {
  it("does not install an MCP-only marketplace until observability is enabled and published", async () => {
    publication.update.mockResolvedValue({ republished: false });
    render(<InstrumentAgentsStep onComplete={() => {}} />);
    expect(publication.update).not.toHaveBeenCalled();
    expect(publication.publish).not.toHaveBeenCalled();
    expect(screen.queryByText("Installer for macos")).toBeNull();
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText("Installer for macos");
    expect(publication.update).toHaveBeenCalledWith({
      security: { sessionHeaderGramSession: "" },
      request: {
        updateMarketplaceSettingsRequestBody: { observabilityEnabled: true },
      },
    });
    expect(publication.publish).toHaveBeenCalledWith({
      security: { sessionHeaderGramSession: "" },
      request: {
        publishPluginsRequestBody: {
          githubUsernames: [],
          includePausedPlugins: false,
        },
      },
    });
    expect(publication.update.mock.invocationCallOrder[0]).toBeLessThan(
      publication.publish.mock.invocationCallOrder[0]!,
    );
  });

  it("keeps the installer held after failed publication and allows retry", async () => {
    publication.update.mockRejectedValueOnce(new Error("Publication failed"));
    render(<InstrumentAgentsStep onComplete={() => {}} />);
    const enable = screen.getByRole("button", {
      name: "Enable and publish observability plugin",
    });
    fireEvent.click(enable);
    await screen.findByRole("alert");
    expect(screen.queryByText("Installer for macos")).toBeNull();
    fireEvent.click(enable);
    await screen.findByText("Installer for macos");
  });

  it("switches the inline installer with the platform tiles, no sheet or fork", async () => {
    render(<InstrumentAgentsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText(/Observability plugin published/);

    expect(screen.getByText("Download installer")).toBeTruthy();
    expect(screen.getByText("Installer for macos")).toBeTruthy();
    expect(screen.queryByRole("tab")).toBeNull();
    expect(screen.queryByRole("dialog")).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "windows" }));

    expect(screen.getByText("Installer for windows")).toBeTruthy();
    expect(screen.queryByText("Installer for macos")).toBeNull();
  });

  it("recommends the MDM rollout and offers no per-platform manual setup", async () => {
    render(<InstrumentAgentsStep onComplete={() => {}} />);
    fireEvent.click(
      screen.getByRole("button", {
        name: "Enable and publish observability plugin",
      }),
    );
    await screen.findByText(/Observability plugin published/);

    expect(screen.getByText("MDM rollout")).toBeTruthy();
    expect(screen.getByText("Recommended")).toBeTruthy();
    expect(screen.getByText("MDM rollout requirements")).toBeTruthy();
    expect(screen.getByText("MDM rollout table")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Cursor/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Codex/ })).toBeNull();
  });
});
