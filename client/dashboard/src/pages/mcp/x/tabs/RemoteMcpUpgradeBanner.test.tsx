import type { RemoteMcpServer } from "@gram/client/models/components/remotemcpserver.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { RemoteMcpUpgradeBanner } from "./RemoteMcpUpgradeBanner";

const mocks = vi.hoisted(() => ({
  server: undefined as RemoteMcpServer | undefined,
  mutate: vi.fn(),
}));

vi.mock("@gram/client/react-query/getRemoteMcpServer.js", () => ({
  useGetRemoteMcpServer: () => ({ data: mocks.server }),
}));
vi.mock("@gram/client/react-query/upgradeRemoteMcpServer.js", () => ({
  useUpgradeRemoteMcpServerMutation: () => ({
    mutate: mocks.mutate,
    reset: vi.fn(),
    isPending: false,
    error: null,
  }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => children,
}));

function serverWith(
  upgrade?: RemoteMcpServer["upgrade"],
  id = "remote-1",
): RemoteMcpServer {
  return {
    id,
    projectId: "project-1",
    url: "https://mcp.example.com/v1",
    transportType: "streamable-http",
    catalogueVersion: "1.0.0",
    upgrade,
    createdAt: new Date(),
    updatedAt: new Date(),
  } as RemoteMcpServer;
}

const queryClient = new QueryClient();

function banner(id = "remote-1") {
  return (
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <RemoteMcpUpgradeBanner remoteMcpServerId={id} />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

function renderBanner() {
  return render(banner());
}

describe("RemoteMcpUpgradeBanner", () => {
  beforeEach(() => {
    mocks.mutate.mockReset();
  });
  afterEach(cleanup);

  it("renders nothing without an upgrade", () => {
    mocks.server = serverWith(undefined);
    const { container } = renderBanner();
    expect(container.innerHTML).toBe("");
  });

  it("warns that users sign in again when the URL changes", () => {
    mocks.server = serverWith({
      version: "2.0.0",
      url: "https://mcp.example.com/v2",
      selfServe: true,
      reconnectRequired: true,
    });
    renderBanner();
    expect(screen.getByText(/This server is on version 1.0.0/)).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Upgrade" }));
    expect(
      screen.getByText(
        /changes to https:\/\/mcp.example.com\/v2. Anyone who signed in through the old URL may need to sign in again/,
      ),
    ).toBeTruthy();

    fireEvent.click(screen.getAllByRole("button", { name: "Upgrade" }).at(-1)!);
    expect(mocks.mutate).toHaveBeenCalledWith(
      {
        request: {
          upgradeServerRequestBody: { id: "remote-1", toVersion: "2.0.0" },
        },
      },
      expect.anything(),
    );
  });

  it("closes an open confirmation when the page shows another server", () => {
    const offer = {
      version: "2.0.0",
      url: "https://mcp.example.com/v2",
      selfServe: true,
      reconnectRequired: true,
    };
    mocks.server = serverWith(offer);
    const view = renderBanner();
    fireEvent.click(screen.getByRole("button", { name: "Upgrade" }));
    expect(screen.getByText("Upgrade to version 2.0.0?")).toBeTruthy();

    mocks.server = serverWith(offer, "remote-2");
    view.rerender(banner("remote-2"));
    expect(screen.queryByText("Upgrade to version 2.0.0?")).toBeNull();
    expect(mocks.mutate).not.toHaveBeenCalled();
  });

  it("says clients stay signed in when the URL is unchanged", () => {
    mocks.server = serverWith({
      version: "1.1.0",
      url: "https://mcp.example.com/v1",
      selfServe: true,
      reconnectRequired: false,
    });
    renderBanner();
    fireEvent.click(screen.getByRole("button", { name: "Upgrade" }));
    expect(screen.getByText(/connected clients stay signed in/)).toBeTruthy();
  });

  it("points at the catalog when the upgrade can't be done in place", () => {
    mocks.server = serverWith({
      version: "2.0.0",
      selfServe: false,
      reconnectRequired: false,
      reason:
        "The new version signs in differently, so reinstall this server from the catalogue to use it.",
    });
    renderBanner();
    expect(screen.queryByRole("button", { name: "Upgrade" })).toBeNull();
    expect(
      screen.getByText(
        /Version 2.0.0 is available.*The new version signs in differently/,
      ),
    ).toBeTruthy();
    expect(screen.getByRole("link", { name: "Open the catalog" })).toBeTruthy();
  });
});
