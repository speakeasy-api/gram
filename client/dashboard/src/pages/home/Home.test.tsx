import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
const state = vi.hoisted(() => ({
  assistantsAvailable: true,
  terminalHome: "disabled" as "enabled" | "disabled" | "loading" | "error",
  canReadAssistants: true,
  projectRead: true,
}));
vi.mock("@/hooks/useFeatureFlag", () => ({
  useFeatureFlag: () => ({ status: state.terminalHome }),
}));
vi.mock("@/components/home/HomeTerminal", () => ({
  HomeTerminal: () => <div data-testid="home-terminal" />,
}));
vi.mock("@/components/home/HomeSections", () => ({
  HomeSections: () => <div data-testid="home-sections" />,
  HomeSectionLeads: () => null,
}));
vi.mock("@/components/home/HomeWidgets", () => ({
  HomeWidgets: () => <div data-testid="home-widgets" />,
}));
vi.mock("@/hooks/useAssistantsAvailability", () => ({
  useAssistantsAvailable: () => state.assistantsAvailable,
  useProjectAssistantAvailable: () => state.assistantsAvailable,
}));
vi.mock("@/components/project/ProjectDashboard", () => ({
  ProjectDashboard: () => <div data-testid="project-dashboard" />,
}));
vi.mock("@/pages/chat/Chat", () => ({
  ChatLanding: () => <div data-testid="chat-landing" />,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("@/components/insights-context", () => ({
  useHideInsightsDock: () => undefined,
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children, scope }: { children: ReactNode; scope: string }) =>
    scope === "assistant:read" && !state.canReadAssistants ? null : (
      <>{children}</>
    ),
}));
vi.mock("@/components/page-layout", () => {
  const Page = Object.assign(
    ({ children }: { children: ReactNode }) => <>{children}</>,
    {
      Header: Object.assign(
        ({ children }: { children?: ReactNode }) => <>{children}</>,
        { Breadcrumbs: () => null },
      ),
      Body: ({ children }: { children: ReactNode }) => <>{children}</>,
    },
  );
  return { Page };
});
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasAnyScope: (scopes: string[]) =>
      (!scopes.includes("assistant:read") || state.canReadAssistants) &&
      (!scopes.includes("project:read") || state.projectRead),
    hasAnyScopeInProject: () => true,
    isLoading: false,
  }),
}));
import Home from "./Home.tsx";

afterEach(() => {
  cleanup();
  state.assistantsAvailable = true;
  state.terminalHome = "disabled";
  state.canReadAssistants = true;
  state.projectRead = true;
});

function Location(): JSX.Element {
  const { pathname, search } = useLocation();
  return <output aria-label="Location">{`${pathname}${search}`}</output>;
}

function renderHome(at = "/"): void {
  render(
    <MemoryRouter initialEntries={[at]}>
      <Home />
      <Location />
    </MemoryRouter>,
  );
}

const address = () =>
  screen.getByRole("status", { name: "Location" }).textContent;

describe("Home", () => {
  it("always renders the normal project overview", () => {
    render(
      <MemoryRouter>
        <Home />
      </MemoryRouter>,
    );
    expect(screen.getByTestId("chat-landing")).toBeTruthy();
    expect(screen.getByTestId("project-dashboard")).toBeTruthy();
  });

  it("leaves out Ask anything on a deployment without assistants", () => {
    state.assistantsAvailable = false;
    render(
      <MemoryRouter>
        <Home />
      </MemoryRouter>,
    );
    expect(screen.queryByTestId("chat-landing")).toBeNull();
    expect(screen.getByTestId("project-dashboard")).toBeTruthy();
  });

  it("renders the terminal homepage when terminal-home is on", () => {
    state.terminalHome = "enabled";
    renderHome();
    expect(
      screen.getByRole("heading", { level: 1, name: "Project Overview" }),
    ).toBeTruthy();
    expect(screen.getByTestId("home-terminal")).toBeTruthy();
    // One set in the scrolling lane, one in the slot under the chat.
    expect(screen.getAllByTestId("home-widgets")).toHaveLength(2);
    expect(screen.getByTestId("home-sections")).toBeTruthy();
    expect(screen.queryByTestId("project-dashboard")).toBeNull();
  });

  it("keeps the normal overview when terminal-home is on but assistants are unavailable", () => {
    state.terminalHome = "enabled";
    state.assistantsAvailable = false;
    renderHome();
    expect(screen.queryByTestId("home-terminal")).toBeNull();
    expect(screen.getByTestId("project-dashboard")).toBeTruthy();
  });

  it("keeps the normal overview when terminal-home is on but the viewer lacks assistant:read", () => {
    state.terminalHome = "enabled";
    state.canReadAssistants = false;
    renderHome();
    expect(screen.queryByTestId("home-terminal")).toBeNull();
    expect(screen.queryByTestId("chat-landing")).toBeNull();
    expect(screen.getByTestId("project-dashboard")).toBeTruthy();
  });

  it("shows a loading state, not either layout, while the flag is loading", () => {
    state.terminalHome = "loading";
    renderHome();
    expect(screen.queryByTestId("home-terminal")).toBeNull();
    expect(screen.queryByTestId("project-dashboard")).toBeNull();
    expect(
      screen.getByRole("status", { name: "Loading the project home" }),
    ).toBeTruthy();
  });

  describe("a shared problem link", () => {
    it("still sends an MCP-only member to MCP", () => {
      state.projectRead = false;
      renderHome("/?problem=p1");
      expect(address()).toBe("/org/projects/project/mcp");
    });

    it.each([
      ["the classic overview", {}],
      ["a flag error", { terminalHome: "error" as const }],
    ])("is left in the address on %s", (_name, patch) => {
      Object.assign(state, patch);
      renderHome("/?problem=p1&tab=usage");
      expect(address()).toBe("/?problem=p1&tab=usage");
    });
  });
});
