import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";

import { PlatformMCPInstallWalkthrough } from "./platform-mcp-install-walkthrough";

// The real CodeBlock reads theme config from a provider this unit test has no
// reason to mount; the snippet text is what the assertions are about.
vi.mock("@/components/code", () => ({
  CodeBlock: ({ children }: { children: string }) => <pre>{children}</pre>,
}));
vi.mock("@/lib/utils", async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  getServerURL: () => "https://localhost:8080",
}));

const MCP_URL = "https://app.example.com/mcp/platform";

const methodButton = (label: string | RegExp) =>
  screen.getByRole("button", { name: label }) as HTMLButtonElement;

afterEach(cleanup);

describe("PlatformMCPInstallWalkthrough", () => {
  it("defaults to the packaged Antigravity install", () => {
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="antigravity"
        mcpUrl={MCP_URL}
      />,
    );
    expect(methodButton(/Marketplace install/).disabled).toBe(false);
    expect(
      screen.getByText(
        "git clone https://localhost:8080/marketplace/local-platform-mcp-marketplace-000000000000.git marketplace",
      ),
    ).toBeTruthy();
    expect(
      screen.getByText(
        "agy plugin install ./marketplace/antigravity-plugins/speakeasy",
      ),
    ).toBeTruthy();
    expect(screen.getByText(/open \/plugin/)).toBeTruthy();
    expect(screen.queryByText(/MCP only/)).toBeNull();
  });

  it("checks for an existing agy server and explains manual authentication", () => {
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="antigravity"
        initialMethod="manual"
        mcpUrl={MCP_URL}
      />,
    );
    expect(screen.getByText(/Check agy mcp list first/)).toBeTruthy();
    expect(
      screen.getByText(
        `agy mcp add --type http speakeasy-platform '${MCP_URL}'`,
      ),
    ).toBeTruthy();
    expect(
      screen.getByText(
        /open \/mcp, select speakeasy-platform, and choose Authenticate/,
      ),
    ).toBeTruthy();
  });

  it("offers the other agent only the remote MCP configuration", () => {
    render(
      <PlatformMCPInstallWalkthrough initialClient="other" mcpUrl={MCP_URL} />,
    );

    // No reviewed package is built for an uncertified agent, so the marketplace
    // route is closed even though it is open to every certified agent.
    expect(methodButton(/Marketplace install/).disabled).toBe(true);

    expect(
      screen.getByText("Add Platform MCP as a remote MCP server"),
    ).toBeTruthy();
    expect(screen.getByText(new RegExp(MCP_URL))).toBeTruthy();
  });

  it("tells the other agent no certified package exists at all", () => {
    render(
      <PlatformMCPInstallWalkthrough initialClient="other" mcpUrl={MCP_URL} />,
    );

    expect(
      screen.getByText(/This agent has no certified plugin package/),
    ).toBeTruthy();
  });

  it("keeps the other agent on the MCP config even when asked for the marketplace", () => {
    // initialMethod names a route the agent has no package for. The walkthrough
    // must not honour it.
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="other"
        initialMethod="marketplace"
        mcpUrl={MCP_URL}
      />,
    );

    expect(
      screen.getByText("Add Platform MCP as a remote MCP server"),
    ).toBeTruthy();
    expect(screen.queryByText(/marketplace add/)).toBeNull();
  });

  it("keeps the marketplace route open for a certified agent", () => {
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="claude_code"
        mcpUrl={MCP_URL}
      />,
    );

    expect(methodButton(/Marketplace install/).disabled).toBe(false);
  });

  it("tells Claude Code users how to open OAuth explicitly", () => {
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="claude_code"
        mcpUrl={MCP_URL}
      />,
    );

    expect(
      screen.getByText(
        /Open \/mcp, select Platform MCP, and choose Authenticate/,
      ),
    ).toBeTruthy();
    expect(screen.getByText(/Restarting alone may not/)).toBeTruthy();
  });

  it("makes restart conditional for an unknown agent", () => {
    render(
      <PlatformMCPInstallWalkthrough initialClient="other" mcpUrl={MCP_URL} />,
    );

    expect(screen.getByText(/Restart your agent if needed/)).toBeTruthy();
  });

  it("installs a certified agent from the local marketplace in development", () => {
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="claude_code"
        mcpUrl={MCP_URL}
      />,
    );

    const text = document.body.textContent!.replace(/\s+/g, " ");
    // The quick commands come first.
    expect(
      screen.getByText(
        "/plugin marketplace add https://localhost:8080/marketplace/local-platform-mcp-marketplace-000000000000.git",
      ),
    ).toBeTruthy();
    expect(
      screen.getByText("/plugin install speakeasy@speakeasy"),
    ).toBeTruthy();
    // Auto-update follows: the /plugin toggle for one user, settings for an org.
    expect(text).toContain("choose Enable auto-update");
    expect(text).toContain(
      '"url": "https://localhost:8080/marketplace/local-platform-mcp-marketplace-000000000000.git"',
    );
    expect(text).toContain('"speakeasy": { "autoUpdate": true,');
    expect(text).toContain('"enabledPlugins": { "speakeasy@speakeasy": true }');
    expect(text.indexOf("/plugin install")).toBeLessThan(
      text.indexOf('"autoUpdate": true'),
    );
  });

  it("gives Cursor a static client ID so it signs in without registering", () => {
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="cursor"
        initialMethod="manual"
        mcpUrl={MCP_URL}
      />,
    );

    const text = document.body.textContent!.replace(/\s+/g, " ");
    expect(text).toContain(
      '"auth": { "CLIENT_ID": "https://cursor.com/oauth/mcp-client.json" }',
    );
    expect(text).toContain(`"url": "${MCP_URL}"`);
    expect(text).toContain(
      "needs Cursor 3.26.13 or later (including the Grok Build app) or Cursor CLI 2026.10.22 or later",
    );
  });

  it("gives Cursor marketplace users the client ID configuration if plugin sign-in fails", () => {
    // Onboarding hides the method switch, so the fallback must carry the
    // configuration itself rather than point at the manual route.
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="cursor"
        initialMethod="marketplace"
        allowMethodSelection={false}
        mcpUrl={MCP_URL}
      />,
    );

    expect(
      screen.getByText(
        "If sign-in fails, add Platform MCP with Cursor's client ID",
      ),
    ).toBeTruthy();
    const text = document.body.textContent!.replace(/\s+/g, " ");
    expect(text).toContain(
      '"auth": { "CLIENT_ID": "https://cursor.com/oauth/mcp-client.json" }',
    );
    expect(text).toContain(`"url": "${MCP_URL}"`);
  });

  it.each(["manual", "marketplace"] as const)(
    "tells Cursor CLI users which file to edit in the %s route",
    (method) => {
      render(
        <PlatformMCPInstallWalkthrough
          initialClient="cursor"
          initialMethod={method}
          allowMethodSelection={false}
          mcpUrl={MCP_URL}
        />,
      );

      expect(document.body.textContent).toContain(
        "With Cursor CLI, merge the speakeasy-platform entry into mcpServers in ~/.cursor/mcp.json instead.",
      );
    },
  );

  it.each(["other", "claude_code", "claude_cowork"] as const)(
    "keeps the Cursor client ID out of the %s configuration",
    (client) => {
      render(
        <PlatformMCPInstallWalkthrough
          initialClient={client}
          initialMethod="manual"
          mcpUrl={MCP_URL}
        />,
      );

      expect(document.body.textContent).not.toContain("CLIENT_ID");
    },
  );

  it("clones the OpenCode package into the directory used by the copy step", () => {
    render(
      <PlatformMCPInstallWalkthrough
        initialClient="opencode"
        mcpUrl={MCP_URL}
      />,
    );

    expect(
      screen.getByText(
        "git clone https://localhost:8080/marketplace/local-platform-mcp-marketplace-000000000000.git marketplace",
      ),
    ).toBeTruthy();
    expect(
      screen.getByText(
        "cp -R marketplace/opencode-plugins/speakeasy/. ~/.config/opencode/",
      ),
    ).toBeTruthy();
  });
});
