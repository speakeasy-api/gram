import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";

import type { PlatformMCPOnboarding } from "@gram/client/models/components/platformmcponboarding.js";
import { PlatformMCPSetupSheet } from "./PlatformMCP";
import { TooltipProvider } from "@/components/ui/Tooltip";

vi.mock("./platform-mcp-install-walkthrough", () => ({
  PlatformMCPInstallWalkthrough: () => <div>Install instructions</div>,
}));

const incompleteState: PlatformMCPOnboarding = {
  enabled: true,
  mcpUrl: "https://example.com/mcp/platform",
  stage: "connect",
  connectionAuthState: "not_connected",
  reauthorizationReason: "",
  serverSetUp: false,
  readinessState: "",
  readinessFreshness: "",
  organizationSetupComplete: false,
};

const server = {
  id: "00000000-0000-0000-0000-000000000001",
  projectSlug: "default",
  projectName: "Default",
  slug: "tickets",
  name: "Tickets",
};

function setup(
  state: PlatformMCPOnboarding = incompleteState,
  serverSettingsHref: string | null = null,
  client: "claude_code" | "other" = "claude_code",
) {
  const onDone = vi.fn();
  const props = {
    open: true,
    onOpenChange: vi.fn(),
    state,
    canAdminister: true,
    activeClient: {
      id: client,
      label: "Claude Code",
      description: "Anthropic CLI & IDE agent",
    },
    installMethod: "manual" as const,
    isMutating: false,
    serverSettingsHref,
    onBackToInstallMethod: vi.fn(),
    onDone,
  };
  const view = render(
    <MemoryRouter>
      <TooltipProvider>
        <PlatformMCPSetupSheet {...props} />
      </TooltipProvider>
    </MemoryRouter>,
  );
  return { ...view, props, onDone };
}

const button = (name: string) =>
  screen.getByRole("button", { name }) as HTMLButtonElement;

const skip = () => fireEvent.click(button("Skip this step"));

afterEach(cleanup);

describe("Platform MCP setup guide", () => {
  it("counts only the agent picker before direct manual setup", () => {
    setup(incompleteState, null, "other");
    expect(screen.getByText("Step 2")).toBeTruthy();
  });

  it("skips every step and finishes", () => {
    const { onDone } = setup();
    expect(button("Next").disabled).toBe(true);
    skip(); // Install and authenticate
    expect(screen.getByText("Add an MCP server")).toBeTruthy();
    skip(); // Add an MCP server
    expect(screen.getByText("Finish setting up the MCP")).toBeTruthy();
    skip(); // Finish setting up the MCP
    expect(screen.getByText("Share it through a plugin")).toBeTruthy();
    expect(button("Next").disabled).toBe(true);
    fireEvent.click(button("Skip and finish guide"));
    expect(onDone).toHaveBeenCalledOnce();
    expect(screen.queryByRole("button", { name: "Dismiss" })).toBeNull();
  });

  it("keeps a live connection while skipping the server steps", () => {
    const { onDone } = setup({
      ...incompleteState,
      connectionAuthState: "active",
    });
    expect(screen.queryByRole("button", { name: "Skip this step" })).toBeNull();
    fireEvent.click(button("Next"));
    skip(); // Add an MCP server
    skip(); // Finish setting up the MCP
    fireEvent.click(button("Skip and finish guide"));
    expect(onDone).toHaveBeenCalledOnce();
  });

  it("completes from live facts", () => {
    const { onDone } = setup({
      ...incompleteState,
      stage: "complete",
      connectionAuthState: "active",
      server,
      serverSetUp: true,
      plugin: { slug: "support", name: "Support", awaitingManualSync: false },
      organizationSetupComplete: true,
    });
    expect(screen.queryByRole("button", { name: "Skip this step" })).toBeNull();
    for (let index = 0; index < 3; index++) {
      fireEvent.click(button("Next"));
    }
    expect(screen.getByText("Setup complete")).toBeTruthy();
    expect(screen.getByText(/Tickets is in the Support plugin/)).toBeTruthy();
    fireEvent.click(button("Done"));
    expect(onDone).toHaveBeenCalledOnce();
  });

  it("sends a server whose check failed to its settings page", () => {
    setup(
      {
        ...incompleteState,
        stage: "check_server",
        connectionAuthState: "active",
        server,
        readinessState: "needs_provider_setup",
        readinessFreshness: "fresh",
      },
      "/org/projects/default/mcp/tickets/settings",
    );
    fireEvent.click(button("Next"));
    fireEvent.click(button("Next"));
    expect(screen.getByText("Tickets needs setup")).toBeTruthy();
    expect(screen.getByText(/Its last check did not pass/)).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Open server settings" })
        .getAttribute("href"),
    ).toBe("/org/projects/default/mcp/tickets/settings");
  });

  it("moves a server with no failed check straight to sharing", () => {
    setup({
      ...incompleteState,
      stage: "share",
      connectionAuthState: "active",
      server,
      serverSetUp: true,
    });
    for (let index = 0; index < 3; index++) {
      fireEvent.click(button("Next"));
    }
    expect(screen.queryByText("Tickets needs setup")).toBeNull();
  });

  it("says an unchecked server has not been checked at sharing", () => {
    setup(
      {
        ...incompleteState,
        stage: "share",
        connectionAuthState: "active",
        server,
        serverSetUp: true,
      },
      "/org/projects/default/mcp/tickets/settings",
    );
    for (let index = 0; index < 3; index++) {
      fireEvent.click(button("Next"));
    }
    expect(screen.getByText(/has not been checked yet/)).toBeTruthy();
    expect(screen.queryByText(/works for you/)).toBeNull();
    expect(
      screen.getByRole("link", { name: "Open server settings" }),
    ).toBeTruthy();
  });

  it("says a checked server works at sharing", () => {
    setup(
      {
        ...incompleteState,
        stage: "share",
        connectionAuthState: "active",
        server,
        serverSetUp: true,
        readinessState: "ready",
        readinessFreshness: "fresh",
      },
      "/org/projects/default/mcp/tickets/settings",
    );
    for (let index = 0; index < 3; index++) {
      fireEvent.click(button("Next"));
    }
    expect(screen.getByText(/The server works for you/)).toBeTruthy();
    expect(
      screen.queryByRole("link", { name: "Open server settings" }),
    ).toBeNull();
  });

  it("does not keep skips when the guide is reopened", () => {
    const { rerender, props } = setup();
    skip();
    const render = (open: boolean) =>
      rerender(
        <MemoryRouter>
          <TooltipProvider>
            <PlatformMCPSetupSheet {...props} open={open} />
          </TooltipProvider>
        </MemoryRouter>,
      );
    render(false);
    render(true);
    expect(screen.getByText("Install and authenticate")).toBeTruthy();
    expect(button("Next").disabled).toBe(true);
    expect(button("Skip this step")).toBeTruthy();
  });
});
