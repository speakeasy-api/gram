import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { Link, MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  scope: undefined as unknown,
  description: undefined as unknown,
  hideDock: vi.fn(),
  insights: vi.fn(),
}));

vi.mock("@/components/insights-dock", () => ({
  InsightsConfig: (props: unknown) => {
    state.insights(props);
    return null;
  },
}));
vi.mock("@gram/client/react-query/aiScanTargets.js", () => ({
  useAiScanTargets: () => ({ data: { targets: [] } }),
}));

const org = vi.hoisted(() => ({ slug: "acme" }));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-1", slug: org.slug }),
}));

vi.mock("@/components/insights-context", () => ({
  useHideInsightsDock: state.hideDock,
}));

vi.mock("@/components/page-templates", () => ({
  TabbedPage: ({
    title,
    description,
    scope,
    primaryAction,
    children,
    tabs,
    activeTab,
  }: {
    tabs: { value: string; label: string; href: string }[];
    activeTab: string;
    title: string;
    description?: string;
    scope: unknown;
    primaryAction?: ReactNode;
    children: ReactNode;
  }) => {
    state.scope = scope;
    state.description = description;
    return (
      <div>
        <h1>{title}</h1>
        <div data-testid="primary-action">{primaryAction}</div>
        <nav>
          {tabs.map((tab) => (
            <Link
              key={tab.value}
              to={tab.href}
              aria-current={activeTab === tab.value ? "page" : undefined}
            >
              {tab.label}
            </Link>
          ))}
        </nav>
        {children}
      </div>
    );
  },
}));

vi.mock("@/pages/security/MCPApprovalsTab", () => ({
  MCPApprovalsTab: () => <div>MCP server inventory</div>,
}));

vi.mock("@/components/shadow-mcp/ShadowMCPPolicySummary", () => ({
  ShadowMCPPolicySummary: () => <div>policy summary</div>,
}));

vi.mock("@/pages/shadow-ai/AIDetectionsTab", () => ({
  AIDetectionsTab: () => <div>AI scan results</div>,
}));
vi.mock("@/pages/device-agent/ai-scan-targets", () => ({
  AiScanTargetsSection: () => <div>Scan target configuration</div>,
}));

import ShadowMCP from "./ShadowMCP";

afterEach(cleanup);

beforeEach(() => {
  state.scope = undefined;
  state.description = undefined;
  state.hideDock.mockClear();
  state.insights.mockClear();
});

describe("ShadowMCP", () => {
  it("shows a single Shadow AI surface with distinct tab labels", () => {
    render(
      <MemoryRouter>
        <ShadowMCP />
      </MemoryRouter>,
    );
    expect(screen.getAllByText("Shadow AI")).toHaveLength(1);
    expect(screen.getByRole("link", { name: "AI Detections" })).toBeTruthy();
  });
  it("restores library insights and leaves the dock visible on Scan Targets", () => {
    render(
      <MemoryRouter initialEntries={["/?tab=targets"]}>
        <ShadowMCP />
      </MemoryRouter>,
    );
    expect(state.hideDock).not.toHaveBeenCalled();
    expect(state.insights).toHaveBeenCalledWith(
      expect.objectContaining({
        title: "Shadow AI target insights",
        contextInfo: expect.stringContaining(
          "Page: Shadow AI, Scan Targets tab",
        ),
        suggestions: expect.any(Array),
      }),
    );
    fireEvent.click(screen.getByRole("link", { name: "AI Detections" }));
    expect(state.hideDock).toHaveBeenCalled();
  });
  it("shows the MCP server inventory to org admins", () => {
    org.slug = "acme";
    render(
      <MemoryRouter>
        <ShadowMCP />
      </MemoryRouter>,
    );

    expect(screen.getByRole("heading", { name: "Shadow AI" })).toBeTruthy();
    expect(screen.getByText("MCP server inventory")).toBeTruthy();
    expect(state.scope).toBe("org:admin");
  });

  it("opens the inventory to the read-only demo with its demo read scope", () => {
    org.slug = "acme-demo";
    render(
      <MemoryRouter>
        <ShadowMCP />
      </MemoryRouter>,
    );

    expect(state.scope).toBe("org:demo_admin_read");
    org.slug = "acme";
  });

  it("states the policy above the inventory instead of a header toggle", () => {
    render(
      <MemoryRouter>
        <ShadowMCP />
      </MemoryRouter>,
    );

    const summary = screen.getByText("policy summary");
    const inventory = screen.getByText("MCP server inventory");
    expect(
      summary.compareDocumentPosition(inventory) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(screen.getByTestId("primary-action").textContent).toBe("");
    expect(screen.queryByRole("link", { name: "Set up policy" })).toBeNull();
  });

  it("keeps the header to one short line and hides the Project Assistant", () => {
    render(
      <MemoryRouter>
        <ShadowMCP />
      </MemoryRouter>,
    );

    expect(state.description).toBe(
      "Review detected MCP servers and AI tools, and configure what device agents scan for.",
    );
    expect(state.hideDock).toHaveBeenCalled();
  });
  it("switches between scan results and configuration without mounting MCP queries", () => {
    render(
      <MemoryRouter>
        <ShadowMCP />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("link", { name: "AI Detections" }));
    expect(screen.getByText("AI scan results")).toBeTruthy();
    expect(screen.queryByText("MCP server inventory")).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "Scan Targets" }));
    expect(screen.getByText("Scan target configuration")).toBeTruthy();
    expect(screen.queryByText("AI scan results")).toBeNull();
    fireEvent.click(screen.getByRole("link", { name: "Shadow MCP" }));
    expect(screen.getByText("MCP server inventory")).toBeTruthy();
  });

  it.each(["ai", "targets", "invalid"])(
    "supports direct tab links: %s",
    (tab) => {
      render(
        <MemoryRouter initialEntries={[`/?tab=${tab}`]}>
          <ShadowMCP />
        </MemoryRouter>,
      );
      const label =
        tab === "ai"
          ? "AI scan results"
          : tab === "targets"
            ? "Scan target configuration"
            : "MCP server inventory";
      expect(screen.getByText(label)).toBeTruthy();
    },
  );
});
