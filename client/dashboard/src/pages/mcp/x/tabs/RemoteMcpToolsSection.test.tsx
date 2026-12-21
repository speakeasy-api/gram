import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { RemoteMcpToolsSection } from "./RemoteMcpToolsSection";

const mocks = vi.hoisted(() => ({
  needsAuth: true,
  startOAuth: vi.fn(),
  list: vi.fn(),
  accessToken: undefined as string | undefined,
  oauthError: false,
  listError: false,
  oauthConnecting: false,
  tools: undefined as
    | undefined
    | Record<string, { unavailable: boolean; unavailableReason?: string }>,
  stored: {} as Record<string, { toolName: string }>,
  canWrite: true,
  chatError: null as Error | null,
  chatRefetch: vi.fn(),
  toolMetadataOptions: undefined as { enabled?: boolean } | undefined,
  syncOptions: undefined as { enabled?: boolean } | undefined,
  sync: vi.fn(),
}));

vi.mock("@/hooks/useProxiedMcpTools", () => ({
  useProxiedMcpTools: (...args: unknown[]) => {
    mocks.list(...args);
    return {
      tools: mocks.tools,
      isLoading: false,
      needsAuth: mocks.needsAuth,
      isError: mocks.listError,
      refetch: vi.fn(),
      error: null,
    };
  },
}));

vi.mock("../../inspect/useToolHealth", async () => {
  const actual = await vi.importActual<
    typeof import("../../inspect/useToolHealth")
  >("../../inspect/useToolHealth");
  return {
    ...actual,
    useToolHealth: () => ({ healthFor: () => undefined, isLoading: false }),
  };
});

vi.mock("../../inspect/useChatSessionHeaders", () => ({
  useChatSessionHeaders: () => ({
    headers: undefined,
    isLoading: false,
    error: mocks.chatError,
    refetch: mocks.chatRefetch,
  }),
}));

vi.mock("@/pages/mcp/inspect-chat/InspectChat", () => ({
  InspectChat: ({ mcpUrl }: { mcpUrl: string }) => (
    <div data-testid="chat" data-url={mcpUrl} />
  ),
}));

vi.mock("@/hooks/useInspectOAuth", () => ({
  useInspectOAuth: ({ serverUrl }: { serverUrl?: string }) => ({
    accessToken: mocks.accessToken,
    serverUrl,
    connect: serverUrl ? () => mocks.startOAuth(serverUrl) : undefined,
    isConnecting: mocks.oauthConnecting,
    error: mocks.oauthError,
  }),
}));

vi.mock("@/hooks/useToolMetadata", () => ({
  useToolMetadata: (_id: string | undefined, opts?: { enabled?: boolean }) => {
    mocks.toolMetadataOptions = opts;
    return {
      metadataByTool: mocks.stored,
      isLoading: false,
      isError: false,
      refetch: vi.fn(),
    };
  },
}));

vi.mock("./useSyncToolMetadata", () => ({
  useSyncToolMetadata: (opts: { enabled?: boolean }) => {
    mocks.syncOptions = opts;
    return {
      sync: mocks.sync,
      isSyncing: false,
      canWrite: mocks.canWrite,
    };
  },
}));

vi.mock("@/lib/utils", async () => {
  const actual =
    await vi.importActual<typeof import("@/lib/utils")>("@/lib/utils");
  return {
    ...actual,
    mcpConnectionUrl: (url: string | undefined) => url,
    getServerURL: () => "https://gram.example",
    firstPartyConnectUrl: (url: string | undefined) =>
      url ? `${url}/connect/first-party` : undefined,
  };
});

function renderSection(
  props: Partial<ComponentProps<typeof RemoteMcpToolsSection>> = {},
): ReturnType<typeof render> {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <TooltipProvider>
          <RemoteMcpToolsSection
            mcpUrl="https://mcp.example/mcp/custom-slug"
            isResolvingUrl={false}
            mcpServerId="mcp-server-1"
            userSessionIssuerId={undefined}
            isDisabled={false}
            authSettingsHref="/settings#authentication"
            platformSlug="server"
            {...props}
          />
        </TooltipProvider>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const connectButton = { name: "Connect account" };

afterEach(() => {
  cleanup();
  mocks.needsAuth = true;
  mocks.startOAuth.mockReset();
  mocks.list.mockReset();
  mocks.accessToken = undefined;
  mocks.oauthError = false;
  mocks.listError = false;
  mocks.oauthConnecting = false;
  mocks.tools = undefined;
  mocks.stored = {};
  mocks.canWrite = true;
  mocks.chatError = null;
  mocks.chatRefetch.mockReset();
  mocks.toolMetadataOptions = undefined;
  mocks.syncOptions = undefined;
  mocks.sync.mockReset();
});

describe("RemoteMcpToolsSection turned off", () => {
  it("links to the availability setting", () => {
    renderSection({
      isDisabled: true,
      availabilityHref: "/settings#settings-general",
    });

    expect(
      screen.getByText(
        "This server is turned off, so agents can't reach its tools.",
      ),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Turn on in settings" })
        .getAttribute("href"),
    ).toBe("/settings#settings-general");
  });
});

describe("RemoteMcpToolsSection chat session", () => {
  it("shows a retryable error when the chat session can't be created", () => {
    mocks.needsAuth = false;
    mocks.chatError = new Error("boom");
    renderSection();

    expect(
      screen.getByText("Couldn't connect to this server to list its tools."),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(mocks.chatRefetch).toHaveBeenCalled();
  });
});

describe("RemoteMcpToolsSection tool list", () => {
  const remote = { remoteMcpServerId: "remote-1" };

  it("separates tools this viewer can't use", () => {
    mocks.needsAuth = false;
    mocks.tools = {
      search: { unavailable: false },
      delete_all: { unavailable: true, unavailableReason: "blocked" },
    };
    renderSection(remote);

    expect(screen.getByText("Not available to you · 1")).toBeTruthy();
    expect(screen.getByText("delete_all")).toBeTruthy();
    expect(screen.getByText("Blocked by a role rule")).toBeTruthy();
    expect(screen.getByText(/1 of 2 tools/)).toBeTruthy();
  });

  it("does not separate the list when every tool is available", () => {
    mocks.needsAuth = false;
    mocks.tools = { search: { unavailable: false } };
    renderSection(remote);

    expect(screen.getByText("search")).toBeTruthy();
    expect(screen.queryByText(/^Not available to you/)).toBeNull();
  });

  it("offers sync to someone who can write once tools are stored", () => {
    mocks.needsAuth = false;
    mocks.tools = { search: { unavailable: false } };
    mocks.stored = { old_tool: { toolName: "old_tool" } };
    renderSection(remote);

    // The notice is one line; the diff and Sync open from Review.
    fireEvent.click(screen.getByRole("button", { name: /review/i }));
    expect(screen.getByRole("button", { name: /sync/i })).toBeTruthy();
  });

  it("loads stored metadata and offers sync for tunneled servers too", () => {
    mocks.needsAuth = false;
    mocks.tools = { search: { unavailable: false } };
    mocks.stored = { old_tool: { toolName: "old_tool" } };
    renderSection({ tunneledMcpServerId: "tunnel-1" });

    expect(mocks.toolMetadataOptions?.enabled).toBe(true);
    expect(mocks.syncOptions?.enabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: /review/i }));
    expect(screen.getByRole("button", { name: /sync/i })).toBeTruthy();
  });

  it("does not offer sync before any tools are stored", () => {
    mocks.needsAuth = false;
    mocks.tools = { search: { unavailable: false } };
    renderSection(remote);

    expect(screen.queryByRole("button", { name: /sync/i })).toBeNull();
  });

  it("does not offer sync to someone who can't write", () => {
    mocks.needsAuth = false;
    mocks.canWrite = false;
    mocks.tools = { search: { unavailable: false } };
    mocks.stored = { old_tool: { toolName: "old_tool" } };
    renderSection(remote);

    expect(screen.queryByRole("button", { name: /sync/i })).toBeNull();
  });
});

describe("RemoteMcpToolsSection tool search", () => {
  it("expands in place, filters, and collapses on Escape", () => {
    mocks.needsAuth = false;
    mocks.tools = {
      search: { unavailable: false },
      archive: { unavailable: false },
    };
    renderSection();

    const field = screen.getByRole("combobox", {
      name: "Search tools",
      hidden: true,
    });
    expect(field.closest("[aria-hidden]")?.getAttribute("aria-hidden")).toBe(
      "true",
    );
    fireEvent.click(screen.getByRole("button", { name: "Search tools" }));
    expect(field.closest("[aria-hidden]")?.getAttribute("aria-hidden")).toBe(
      "false",
    );
    fireEvent.change(field, { target: { value: "archi" } });
    expect(screen.getByText("1 of 2 tools")).toBeTruthy();
    expect(screen.queryByText("search")).toBeNull();

    fireEvent.keyDown(field, { key: "Escape" });
    expect(screen.getByText("search")).toBeTruthy();
    // Focus returns to the search button rather than dropping to the page.
    expect(document.activeElement).toBe(
      screen.getByRole("button", { name: "Search tools" }),
    );
  });

  it("moves an active row with the arrow keys and picks it with Enter", () => {
    mocks.needsAuth = false;
    mocks.tools = {
      archive: { unavailable: false },
      search: { unavailable: false },
    };
    renderSection();

    fireEvent.click(screen.getByRole("button", { name: "Search tools" }));
    const field = screen.getByRole("combobox", { name: "Search tools" });
    fireEvent.keyDown(field, { key: "ArrowDown" });
    fireEvent.keyDown(field, { key: "ArrowDown" });
    const active = document.getElementById(
      field.getAttribute("aria-activedescendant") ?? "",
    );
    expect(active?.textContent).toContain("search");
    fireEvent.keyDown(field, { key: "Enter" });
    expect(
      screen.getByRole("option", { name: /search/, selected: true }),
    ).toBeTruthy();
    // Focus stays in the field while the arrows move.
    expect(document.activeElement).toBe(field);
  });

  it("collapses on blur only when the query is empty", () => {
    mocks.needsAuth = false;
    mocks.tools = { search: { unavailable: false } };
    renderSection();

    fireEvent.click(screen.getByRole("button", { name: "Search tools" }));
    const field = screen.getByRole("combobox", { name: "Search tools" });
    fireEvent.change(field, { target: { value: "se" } });
    fireEvent.blur(field);
    expect(screen.queryByRole("button", { name: "Search tools" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Close search" }));
    expect(screen.getByRole("button", { name: "Search tools" })).toBeTruthy();
  });

  it("offers no search when the server lists no tools", () => {
    mocks.needsAuth = false;
    mocks.tools = {};
    renderSection();

    expect(screen.queryByRole("button", { name: "Search tools" })).toBeNull();
    expect(screen.queryByPlaceholderText(/Search 0 tools/)).toBeNull();
  });
});

describe("RemoteMcpToolsSection connect prompt", () => {
  it("does not open first-party connect when the server has no issuer", () => {
    renderSection();

    expect(screen.queryByRole("button", connectButton)).toBeNull();
    expect(screen.getByText(/no authentication configured yet/i)).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Configure authentication" }),
    ).toBeTruthy();
    expect(mocks.startOAuth).not.toHaveBeenCalled();
  });

  it("starts OAuth on the platform slug without listing tools before consent", () => {
    mocks.needsAuth = false;
    renderSection({ userSessionIssuerId: "issuer-1" });
    expect(mocks.list).toHaveBeenLastCalledWith(
      "https://gram.example/mcp/server",
      expect.objectContaining({ enabled: false }),
    );
    fireEvent.click(screen.getByRole("button", connectButton));
    expect(mocks.startOAuth).toHaveBeenCalledWith(
      "https://gram.example/mcp/server",
    );
  });

  it("lists tools using the exchanged token on the same resource", () => {
    mocks.needsAuth = false;
    mocks.accessToken = "oauth-token";
    renderSection({ userSessionIssuerId: "issuer-1" });
    expect(mocks.list).toHaveBeenLastCalledWith(
      "https://gram.example/mcp/server",
      expect.objectContaining({
        enabled: true,
        headers: { Authorization: "Bearer oauth-token" },
      }),
    );
  });

  it("offers Reconnect only while signed in, even when the tools fail to load", () => {
    mocks.needsAuth = false;
    const reconnect = { name: "Reconnect" };
    const { unmount } = renderSection({ userSessionIssuerId: "issuer-1" });
    expect(screen.queryByRole("button", reconnect)).toBeNull();
    unmount();

    mocks.accessToken = "oauth-token";
    mocks.listError = true;
    renderSection({ userSessionIssuerId: "issuer-1" });
    fireEvent.click(screen.getByRole("button", reconnect));
    expect(mocks.startOAuth).toHaveBeenCalledWith(
      "https://gram.example/mcp/server",
    );
  });

  it("disables Reconnect while sign-in starts", () => {
    mocks.needsAuth = false;
    mocks.accessToken = "oauth-token";
    mocks.oauthConnecting = true;
    renderSection({ userSessionIssuerId: "issuer-1" });
    expect(
      screen
        .getByRole("button", { name: "Reconnect" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  it("offers one way to sign in again when the server refuses the session", () => {
    mocks.accessToken = "oauth-token";
    renderSection({ userSessionIssuerId: "issuer-1" });
    expect(screen.getByRole("button", connectButton)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Reconnect" })).toBeNull();
  });

  it("lets a viewer retry when OAuth sign-in cannot start", () => {
    mocks.needsAuth = false;
    mocks.oauthError = true;
    renderSection({ userSessionIssuerId: "issuer-1" });
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(mocks.startOAuth).toHaveBeenCalledWith(
      "https://gram.example/mcp/server",
    );
  });

  it("lists on public tunnels anonymously even if an issuer is configured", () => {
    mocks.needsAuth = false;
    renderSection({
      userSessionIssuerId: "issuer-1",
      tunneledMcpServerId: "tunnel-1",
      visibility: "public",
    });

    expect(screen.queryByRole("button", connectButton)).toBeNull();
    expect(mocks.list).toHaveBeenLastCalledWith(
      "https://mcp.example/mcp/custom-slug",
      expect.objectContaining({ enabled: true, headers: undefined }),
    );
  });

  it("does not suggest configuring an issuer when an anonymous tunnel refuses listing", () => {
    renderSection({
      userSessionIssuerId: "issuer-1",
      tunneledMcpServerId: "tunnel-1",
      visibility: "public",
    });

    expect(screen.queryByRole("button", connectButton)).toBeNull();
    expect(screen.getByText(/Connect isn't available/)).toBeTruthy();
  });

  it("keeps tool listing off and hides the prompt while sign-in starts", () => {
    mocks.needsAuth = false;
    mocks.oauthConnecting = true;
    renderSection({ userSessionIssuerId: "issuer-1" });

    expect(screen.queryByRole("button", connectButton)).toBeNull();
    expect(mocks.list).toHaveBeenLastCalledWith(
      "https://gram.example/mcp/server",
      expect.objectContaining({ enabled: false }),
    );
  });

  it("uses the custom-domain OAuth and MCP routes when there is no platform address", () => {
    mocks.needsAuth = false;
    const props = { userSessionIssuerId: "issuer-1", platformSlug: undefined };
    const customUrl = "https://mcp.example/mcp/custom-slug";
    const beforeConsent = renderSection(props);
    fireEvent.click(screen.getByRole("button", connectButton));
    expect(mocks.startOAuth).toHaveBeenCalledWith(customUrl);
    beforeConsent.unmount();

    mocks.accessToken = "custom-oauth-token";
    renderSection(props);
    expect(mocks.list).toHaveBeenLastCalledWith(
      customUrl,
      expect.objectContaining({
        enabled: true,
        headers: { Authorization: "Bearer custom-oauth-token" },
      }),
    );
  });

  it("does not offer connect when there is no resolved MCP address", () => {
    renderSection({
      userSessionIssuerId: "issuer-1",
      platformSlug: undefined,
      mcpUrl: undefined,
    });

    expect(screen.queryByRole("button", connectButton)).toBeNull();
    expect(screen.getByText(/Connect isn't available/i)).toBeTruthy();
  });

  it("keeps unlisted stored tools by default on Inspect sync and only removes them when opted in", () => {
    mocks.needsAuth = false;
    mocks.tools = {
      visible_tool: { unavailable: false },
    };
    mocks.stored = {
      visible_tool: { toolName: "visible_tool" },
      hidden_by_consent: { toolName: "hidden_by_consent" },
    };

    renderSection({
      tunneledMcpServerId: "tunnel-1",
      visibility: "private",
    });

    fireEvent.click(screen.getByRole("button", { name: /Review/i }));
    expect(
      screen.getByText(/will be kept unless selected below/i),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Sync tool list" }));
    expect(mocks.sync).toHaveBeenLastCalledWith({ removeUnlisted: false });

    fireEvent.click(
      screen.getByRole("checkbox", {
        name: /Also remove 1 tool not listed in this session/i,
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Sync tool list" }));
    expect(mocks.sync).toHaveBeenLastCalledWith({ removeUnlisted: true });
  });
});
