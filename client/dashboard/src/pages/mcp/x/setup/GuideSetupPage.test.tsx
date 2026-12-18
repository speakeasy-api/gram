import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { GuideSetupPage } from "./GuideSetupPage";
import type { McpServer } from "@gram/client/models/components/mcpserver";

const state = vi.hoisted(() => ({
  guide: {} as Record<string, unknown>,
}));
vi.mock("@gram/client/react-query/getMCPSetupDocs.js", () => ({
  useGetMCPSetupDocs: () => ({
    isPending: false,
    data: { guides: [state.guide] },
  }),
}));
vi.mock("@/components/setup-guide/SetupGuidePanel", () => ({
  SetupGuidePanel: () => <p>guide body</p>,
}));
vi.mock("@/components/setup-guide/SetupGuideStep", () => ({
  SetupGuideDoneButton: ({ done }: { done: boolean }) => (
    <button type="button">{done ? "Mark not done" : "Mark done"}</button>
  ),
}));

const SERVER = { id: "server", name: "Example" } as McpServer;

function renderPage() {
  render(
    <MemoryRouter>
      <GuideSetupPage
        serverUrl="https://mcp.example.com/mcp"
        mcpServer={SERVER}
        overviewHref="/overview"
      />
    </MemoryRouter>,
  );
}

afterEach(cleanup);
beforeEach(() => {
  state.guide = { slug: "example", title: "Example", remotes: [] };
});

it("shows a guide that needs no setup without asking to mark it done", () => {
  state.guide = { ...state.guide, setupRequired: false };
  renderPage();
  expect(
    screen.getByRole("region", { name: "Example setup guide" }),
  ).toBeDefined();
  expect(screen.getByRole("link", { name: "Open in Docs" })).toBeDefined();
  expect(screen.getByText(/Nothing to set up in Example/)).toBeDefined();
  expect(
    screen.queryByRole("button", { name: /^Mark (not )?done$/ }),
  ).toBeNull();
});

it.each([true, undefined])(
  "asks to mark the guide done when setupRequired is %s",
  (setupRequired) => {
    state.guide = { ...state.guide, setupRequired };
    renderPage();
    expect(screen.getByRole("button", { name: "Mark done" })).toBeDefined();
    expect(screen.queryByText(/Nothing to set up/)).toBeNull();
  },
);
