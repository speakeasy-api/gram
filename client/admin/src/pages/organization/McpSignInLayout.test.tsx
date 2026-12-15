import { cleanup, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { routeTree } from "@/routeTree.gen";
import { anOrganization } from "@/test/fixtures";
import { renderRouteTree } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  getSession: vi.fn(),
  getOrganization: vi.fn(),
  listOrganizationProjects: vi.fn(),
  usage: vi.fn(),
}));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return {
    ...actual,
    getSession: mocks.getSession,
    getOrganization: mocks.getOrganization,
    listOrganizationProjects: mocks.listOrganizationProjects,
  };
});

vi.mock("@/lib/gramAdminClient", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminClient")>();
  return {
    ...actual,
    organizationDcrUsageQuery: (organizationID: string) => ({
      queryKey: [...actual.organizationDcrUsageKeyPrefix, organizationID],
      queryFn: () => mocks.usage(organizationID),
      retry: false,
    }),
  };
});

const ORG = anOrganization();

beforeEach(() => {
  mocks.getSession.mockReset();
  mocks.getSession.mockResolvedValue({
    email: "ops@example.test",
    name: "Ops",
  });
  mocks.getOrganization.mockReset();
  mocks.getOrganization.mockResolvedValue(ORG);
  mocks.listOrganizationProjects.mockReset();
  mocks.listOrganizationProjects.mockResolvedValue({ projects: [] });
  mocks.usage.mockReset();
  mocks.usage.mockResolvedValue({
    organizationId: ORG.id,
    generatedAt: new Date("2026-12-14T00:00:00Z"),
    windowStart: new Date("2026-11-14T00:00:00Z"),
    issuers: [],
    issuersTruncated: false,
    clientsTruncated: false,
  });
});

afterEach(cleanup);

describe("MCP Sign-in", () => {
  it("opens its first view from the section's own address", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: `/organizations/${ORG.slug}/mcp-sign-in`,
    });

    await screen.findByText("This organization has no MCP sign-ins.");
    expect(router.state.location.pathname).toBe(
      `/organizations/${ORG.slug}/mcp-sign-in/client-registration`,
    );
    expect(
      screen.getByRole("heading", { level: 2, name: "MCP Sign-in" }),
    ).toBeTruthy();
    expect(
      screen.getByRole("heading", {
        level: 3,
        name: "Dynamic Client Registration",
      }),
    ).toBeTruthy();
  });

  it("marks the open view in its tabs and in the organization's sidebar", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/organizations/${ORG.slug}/mcp-sign-in/client-registration`,
    });
    await screen.findByText("This organization has no MCP sign-ins.");

    const views = screen.getByRole("navigation", {
      name: "MCP sign-in views",
    });
    const tab = views.querySelector('a[aria-current="page"]');
    expect(tab?.textContent).toBe("Client registration");

    const sidebar = screen
      .getAllByRole("link", { name: "MCP Sign-in" })
      .find((link) => link.getAttribute("aria-current") === "page");
    expect(sidebar).toBeTruthy();
  });
});
