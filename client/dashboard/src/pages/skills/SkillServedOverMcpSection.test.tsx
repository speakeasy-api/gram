import { TooltipProvider } from "@/components/ui/Tooltip";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  grants: [] as Array<{
    scope: string;
    selectors: Array<Record<string, string>>;
  }>,
  links: [] as unknown[],
  linkMutate: vi.fn(),
  unlinkMutate: vi.fn(),
}));

vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({ session: "session-a" }),
  useProject: () => ({ id: "project-a", slug: "project-a" }),
  useOrganization: () => ({ id: "org-a" }),
}));
vi.mock("@/hooks/useRBAC", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/hooks/useRBAC")>()),
  useRBAC: () => ({ grants: state.grants, isLoading: false }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("@/hooks/useDrainInfiniteQuery", () => ({
  useDrainInfiniteQuery: () => undefined,
}));
vi.mock("@/pages/plugins/usePluginServerQueries", () => ({
  usePluginServerQueries: () => ({
    toolsetsQuery: {
      data: { toolsets: [{ id: "toolset-a", slug: "billing" }] },
    },
    serversQuery: {
      data: {
        mcpServers: [
          { id: "toolset-a", toolsetId: "toolset-a", slug: "billing" },
          { id: "wrapper-2", toolsetId: "toolset-a", slug: "billing-team" },
          {
            id: "host-3",
            toolsetId: "toolset-b",
            slug: "payments",
            toolset: { hostingMcpServerId: "host-3" },
          },
        ],
      },
    },
  }),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock("@gram/client/react-query/skillLinks.js", () => ({
  useSkillLinksInfinite: () => ({
    data: { pages: [{ result: { links: state.links } }] },
    hasNextPage: false,
    error: null,
  }),
  invalidateAllSkillLinks: vi.fn(),
}));
vi.mock("@gram/client/react-query/linkSkill.js", () => ({
  useLinkSkillMutation: () => ({ mutate: state.linkMutate, isPending: false }),
}));
vi.mock("@gram/client/react-query/unlinkSkill.js", () => ({
  useUnlinkSkillMutation: () => ({
    mutate: state.unlinkMutate,
    isPending: false,
  }),
}));

import { SkillServedOverMcpSection } from "./SkillServedOverMcpSection";

function link(id: string, overrides: Record<string, unknown>) {
  return {
    id,
    skillId: "skill-a",
    skillName: "skill-a",
    skillDisplayName: "Skill A",
    hasValidVersion: true,
    createdAt: new Date(),
    ...overrides,
  };
}

function renderSection() {
  return render(
    <TooltipProvider>
      <MemoryRouter>
        <SkillServedOverMcpSection
          skillId="skill-a"
          skillDisplayName="Skill A"
        />
      </MemoryRouter>
    </TooltipProvider>,
  );
}

const projectWrite = {
  scope: "project:write",
  selectors: [{ resourceId: "project-a" }],
};

afterEach(cleanup);
beforeEach(() => {
  state.grants = [];
  state.linkMutate.mockReset();
  state.unlinkMutate.mockReset();
  state.links = [
    link("l1", {
      targetKind: "mcp_server",
      mcpServerId: "toolset-a",
      targetName: "Billing",
    }),
    link("l2", {
      targetKind: "mcp_server",
      mcpServerId: "wrapper-2",
      targetName: "Billing (team)",
    }),
    link("l4", {
      targetKind: "mcp_server",
      mcpServerId: "host-3",
      targetName: "Payments",
    }),
    link("l3", {
      targetKind: "meta_mcp_server",
      metaMcpServerId: "gw",
      targetName: "Ops gateway",
    }),
  ];
});

describe("SkillServedOverMcpSection", () => {
  it("links each server and gateway to the tab that manages it", () => {
    renderSection();
    expect(
      screen.getByRole("link", { name: "Billing" }).getAttribute("href"),
    ).toBe("/org/projects/project/mcp/billing/skills");
    // A server the API names as its toolset's host has the tab too, even
    // when its id differs from the toolset's.
    expect(
      screen.getByRole("link", { name: "Payments" }).getAttribute("href"),
    ).toBe("/org/projects/project/mcp/payments/skills");
    expect(
      screen.getByRole("link", { name: "Ops gateway" }).getAttribute("href"),
    ).toBe("/org/projects/project/mcp/gateway/gw/skills");
    // Another server built on the toolset has no Skills tab of its own.
    expect(screen.queryByRole("link", { name: "Billing (team)" })).toBeNull();
    expect(screen.getByText("Billing (team)")).toBeDefined();
  });

  it("adds the skill to the organization gateway for project writers", () => {
    state.grants = [projectWrite];
    renderSection();
    fireEvent.click(screen.getByText("Add to organization gateway"));
    expect(state.linkMutate).toHaveBeenCalledWith(
      {
        request: {
          linkSkillRequestBody: {
            id: "skill-a",
            targetKind: "organization_gateway",
          },
        },
      },
      expect.anything(),
    );
  });

  it("hides the organization gateway action once the skill is served there", () => {
    state.grants = [projectWrite];
    state.links = [link("l4", { targetKind: "organization_gateway" })];
    renderSection();
    expect(screen.queryByText("Add to organization gateway")).toBeNull();
    fireEvent.click(screen.getByLabelText("Remove from Organization gateway"));
    expect(state.unlinkMutate).toHaveBeenCalledWith(
      { request: { unlinkSkillRequestBody: { linkId: "l4" } } },
      expect.anything(),
    );
  });

  it("marks a server that has no valid version of the skill to serve", () => {
    state.links = [
      link("l1", {
        targetKind: "mcp_server",
        mcpServerId: "toolset-a",
        targetName: "Billing",
        hasValidVersion: false,
      }),
      link("l3", {
        targetKind: "meta_mcp_server",
        metaMcpServerId: "gw",
        targetName: "Ops gateway",
      }),
    ];
    renderSection();
    const row = (name: string) =>
      screen.getByRole("link", { name }).closest("li")?.textContent ?? "";
    expect(row("Billing")).toMatch(/No valid version/);
    expect(row("Ops gateway")).toMatch(/Latest/);
    expect(row("Ops gateway")).not.toMatch(/No valid version/);
  });

  it("hides write controls from readers", () => {
    renderSection();
    expect(screen.queryByText("Add to organization gateway")).toBeNull();
    expect(screen.queryByLabelText("Remove from Billing")).toBeNull();
  });
});
