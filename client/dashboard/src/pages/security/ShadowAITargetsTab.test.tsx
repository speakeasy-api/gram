import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ShadowAITargetsTab } from "./ShadowAITargetsTab";

vi.mock("@/routes", () => ({
  useRoutes: () => ({
    shadowMCP: { href: () => "/org/projects/project/shadow-mcp" },
  }),
}));
// An org admin: the gate lets the body through. The mock records what the
// gate was asked for so the test can pin the scope.
const org = vi.hoisted(() => ({ slug: "acme" }));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-1", slug: org.slug }),
}));

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    scope,
    level,
    children,
  }: {
    scope: string;
    level: string;
    children: ReactNode;
  }) => (
    <div data-testid="gate" data-scope={scope} data-level={level}>
      {children}
    </div>
  ),
}));
// The handoff must not mount the editor or read its data on Guardrails.
vi.mock("@/pages/device-agent/ai-scan-targets", () => ({
  AiScanTargetsSection: () => {
    throw new Error("Target editor must live on Shadow AI");
  },
}));

afterEach(cleanup);

describe("ShadowAITargetsTab", () => {
  it("links to configuration on Shadow AI rather than duplicating the editor", () => {
    render(
      <MemoryRouter>
        <ShadowAITargetsTab />
      </MemoryRouter>,
    );
    expect(
      screen
        .getByRole("link", { name: "Open Shadow AI configuration" })
        .getAttribute("href"),
    ).toBe("/org/projects/project/shadow-mcp?tab=targets");
    expect(
      screen.getByRole("heading", {
        name: "Shadow AI configuration has moved",
      }),
    ).toBeTruthy();
  });

  it("retains the org-admin gate", () => {
    render(
      <MemoryRouter>
        <ShadowAITargetsTab />
      </MemoryRouter>,
    );
    expect(screen.getByTestId("gate").getAttribute("data-scope")).toBe(
      "org:admin",
    );
    expect(screen.getByTestId("gate").getAttribute("data-level")).toBe("page");
  });

  it("lets the read-only demo view the library with its demo read scope", () => {
    org.slug = "acme-demo";
    render(
      <MemoryRouter>
        <ShadowAITargetsTab />
      </MemoryRouter>,
    );

    const gate = screen.getByTestId("gate");
    expect(gate.getAttribute("data-scope")).toBe("org:demo_admin_read");
    org.slug = "acme";
  });
});
