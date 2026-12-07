import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PluginDistributionLine } from "./PluginDistributionLine";

const state = vi.hoisted(() => ({
  canWrite: true,
  canReadOrg: true,
  plugins: undefined as
    | {
        plugins: {
          id: string;
          name: string;
          servers?: { mcpServerId?: string; addressIssue?: string }[];
        }[];
      }
    | undefined,
  usePlugins: vi.fn(),
}));

vi.mock("@/hooks/usePluginWriteAccess", () => ({
  usePluginWriteAccess: () => state.canWrite,
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasAnyScope: () => state.canReadOrg, isLoading: false }),
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org" }),
  useProject: () => ({ id: "project" }),
}));
// The real gate, with its request-access prompt, is covered by
// require-scope.test.tsx. This stand-in records how the line configures it
// and, like the real one, opens its prompt on a click captured from inside.
vi.mock("@/components/require-scope", async () => {
  const { useState } = await import("react");
  return {
    RequireScope: ({
      check,
      level,
      denied,
      reason,
      children,
    }: {
      check: { scope: string; resourceId: string };
      level: string;
      denied?: boolean;
      reason: string;
      children: React.ReactNode;
    }) => {
      const [open, setOpen] = useState(false);
      return (
        <div
          data-testid="scope-disabled"
          data-level={level}
          data-denied={String(denied)}
          data-check={`${check.scope}:${check.resourceId}`}
          onClickCapture={() => setOpen(true)}
        >
          {children}
          {open && <div role="dialog">{reason}</div>}
        </div>
      );
    },
  };
});
vi.mock("@/pages/plugins/usePluginQueryScope", () => ({
  usePluginQueryScope: () => ({ gramProject: "p", gramSession: "s" }),
}));
vi.mock("@/routes", () => ({
  useRoutes: () => ({
    plugins: { detail: { href: (id: string) => `/plugins/${id}` } },
  }),
}));
vi.mock("@gram/client/react-query/plugins", () => ({
  usePlugins: (...args: unknown[]) => {
    state.usePlugins(...args);
    return { data: state.plugins };
  },
}));

const server = {
  kind: "mcp-server" as const,
  id: "server-a",
  slug: "server-a",
  name: "Server",
};

function renderLine() {
  return render(
    <PluginDistributionLine server={server} settingsHref="/settings#plugins" />,
    { wrapper: MemoryRouter },
  );
}

afterEach(() => {
  cleanup();
  state.canWrite = true;
  state.canReadOrg = true;
  state.plugins = undefined;
  state.usePlugins.mockReset();
});

describe("PluginDistributionLine", () => {
  it("lists the server's plugins alphabetically as links, behind the count", () => {
    state.plugins = {
      plugins: [
        { id: "z", name: "zeta", servers: [{ mcpServerId: "server-a" }] },
        { id: "o", name: "Other", servers: [{ mcpServerId: "server-b" }] },
        { id: "a", name: "Alpha", servers: [{ mcpServerId: "server-a" }] },
      ],
    };
    renderLine();
    expect(screen.getByText("Distributed in")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Manage plugins" }).getAttribute("href"),
    ).toBe("/settings#plugins");

    fireEvent.click(screen.getByRole("button", { name: "2 plugins" }));
    const links = screen
      .getByRole("list", { name: "Plugins this server is in" })
      .querySelectorAll("a");
    expect(
      [...links].map((a) => [a.textContent, a.getAttribute("href")]),
    ).toEqual([
      ["Alpha", "/plugins/a"],
      ["zeta", "/plugins/z"],
    ]);
  });

  it("says a member with no usable address can't be published, and why", () => {
    state.plugins = {
      plugins: [
        {
          id: "a",
          name: "Alpha",
          servers: [
            { mcpServerId: "server-a", addressIssue: "no_public_endpoint" },
          ],
        },
      ],
    };
    renderLine();
    expect(screen.queryByText("Distributed in")).toBeNull();
    expect(screen.getByText("but can't be published")).toBeTruthy();
    expect(
      screen.getByText("Add an endpoint so this server has a public address."),
    ).toBeTruthy();
  });

  it("says one plugin in the singular", () => {
    state.plugins = {
      plugins: [
        { id: "a", name: "Alpha", servers: [{ mcpServerId: "server-a" }] },
      ],
    };
    renderLine();
    expect(screen.getByRole("button", { name: "1 plugin" })).toBeTruthy();
  });

  it("offers to add the server to a plugin when it is in none", () => {
    state.plugins = { plugins: [] };
    renderLine();
    expect(screen.getByText("Not in a plugin yet")).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
    expect(
      screen
        .getByRole("link", { name: "Add to a plugin" })
        .getAttribute("href"),
    ).toBe("/settings#plugins");
  });

  it("renders nothing until plugins load", () => {
    const { container } = renderLine();
    expect(container.innerHTML).toBe("");
  });

  it("greys the line out, with nothing to click, for people who cannot edit plugins", () => {
    state.canWrite = false;
    state.plugins = {
      plugins: [
        { id: "a", name: "Alpha", servers: [{ mcpServerId: "server-a" }] },
      ],
    };
    renderLine();
    const disabled = screen.getByTestId("scope-disabled");
    expect(disabled.getAttribute("data-level")).toBe("component");
    // Forced, so a plugin grant overridden by an exclusion is still greyed.
    expect(disabled.getAttribute("data-denied")).toBe("true");
    expect(disabled.getAttribute("data-check")).toBe("plugin:write:project");
    expect(disabled.textContent).toBe("Distributed in1 plugin·Manage plugins");
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByRole("button", { name: "1 plugin" })).toBeNull();
  });

  it("opens the permission prompt from a focusable button", () => {
    state.canWrite = false;
    state.plugins = { plugins: [] };
    renderLine();
    const action = screen.getByRole("button", { name: "Add to a plugin" });
    // Announced as available: it is how the restriction gets explained.
    expect(action.getAttribute("aria-disabled")).toBeNull();
    expect(action.getAttribute("aria-haspopup")).toBe("dialog");
    action.focus();
    expect(document.activeElement).toBe(action);
    fireEvent.click(action);
    expect(screen.getByRole("dialog").textContent).toBe(
      "You don't have permission to manage this server's plugins.",
    );
  });

  it("tells people who cannot edit plugins when the server can't be published", () => {
    state.canWrite = false;
    state.plugins = {
      plugins: [
        {
          id: "a",
          name: "Alpha",
          servers: [
            { mcpServerId: "server-a", addressIssue: "no_public_endpoint" },
          ],
        },
      ],
    };
    renderLine();
    expect(screen.getByTestId("scope-disabled").textContent).toBe(
      "In1 pluginbut can't be published·Manage plugins" +
        "Add an endpoint so this server has a public address.",
    );
  });

  it("shows the greyed line without a count, and reads nothing, for people who cannot read plugins", () => {
    state.canWrite = false;
    state.canReadOrg = false;
    state.plugins = { plugins: [] };
    renderLine();
    expect(screen.getByTestId("scope-disabled").textContent).toBe(
      "Manage plugins",
    );
    expect(state.usePlugins).not.toHaveBeenCalled();
  });
});
