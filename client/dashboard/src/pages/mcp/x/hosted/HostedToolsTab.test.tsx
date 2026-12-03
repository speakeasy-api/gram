import { TooltipProvider } from "@/components/ui/Tooltip";
import type { Tool, Toolset } from "@/lib/toolTypes";
import { canInGrants, hasScopeInGrants } from "@/hooks/useRBAC";
import type { Check } from "@/lib/authz.gen";
import type { Scope } from "@gram/client/models/components/rolegrant.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { HostedToolsTab } from "./HostedToolsTab";

type TestGrant = Parameters<typeof canInGrants>[0][number];

const mocks = vi.hoisted(() => ({
  grants: [] as TestGrant[],
  fullToolset: undefined as Toolset | undefined,
}));

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-1", slug: "default", name: "Default" }),
}));

vi.mock("@/hooks/useRBAC", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/hooks/useRBAC")>();
  return {
    ...actual,
    useRBAC: () => ({
      hasScope: (scope: Scope, resourceId?: string) =>
        hasScopeInGrants(mocks.grants, scope, resourceId),
      can: (check: Check) => canInGrants(mocks.grants, check),
    }),
  };
});

vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({
    toolsets: { updateBySlug: vi.fn() },
    templates: { update: vi.fn() },
    variations: { upsertGlobal: vi.fn() },
  }),
}));

vi.mock("@/contexts/Telemetry", () => ({
  useTelemetry: () => ({ capture: vi.fn() }),
}));

vi.mock("@/contexts/CommandPalette", () => ({
  useCommandPalette: () => ({
    open: false,
    addActions: vi.fn(),
    removeActions: vi.fn(),
    setContextBadge: vi.fn(),
  }),
}));

vi.mock("react-router", () => ({
  useNavigate: () => vi.fn(),
}));

vi.mock("@/hooks/toolTypes", () => ({
  useLatestDeployment: () => ({ data: undefined }),
  useToolset: () => ({
    data: mocks.fullToolset,
    refetch: vi.fn(),
  }),
}));

vi.mock("@gram/client/react-query/listToolsetToolFilters.js", () => ({
  useListToolsetToolFilters: () => ({ data: undefined }),
  invalidateListToolsetToolFilters: vi.fn(),
}));

vi.mock("@gram/client/react-query/updateToolset.js", () => ({
  useUpdateToolsetMutation: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@/pages/toolsets/AddToolsDialog", () => ({
  AddToolsDialog: () => null,
}));

vi.mock("@/components/table-row-context-menu", () => ({
  TableRowContextMenu: ({ children }: { children: ReactNode }) => (
    <>{children}</>
  ),
}));

vi.mock("@/components/ui/MoreActions", () => ({
  MoreActions: ({
    actions,
  }: {
    actions: { label: string; onClick: () => void }[];
  }) => (
    <div data-testid="row-actions">
      {actions.map((action) => (
        <button key={action.label} type="button" onClick={action.onClick}>
          {action.label}
        </button>
      ))}
    </div>
  ),
}));

const httpTool: Tool = {
  type: "http",
  id: "http-1",
  projectId: "project-1",
  assetId: "asset-1",
  toolUrn: "tools:http:src:list_items",
  canonicalName: "list_items",
  name: "list_items",
  description: "List items",
  httpMethod: "GET",
  path: "/items",
  schema: "{}",
  createdAt: new Date("2026-01-01T00:00:00Z"),
  updatedAt: new Date("2026-01-01T00:00:00Z"),
} as unknown as Tool;

const promptTool: Tool = {
  type: "prompt",
  id: "tpl-1",
  projectId: "project-1",
  historyId: "hist-1",
  toolUrn: "tools:prompt:prompt:greet",
  canonicalName: "greet",
  name: "greet_alias",
  description: "Greet a user",
  prompt: "Hello {{name}}",
  schema: "{}",
  engine: "mustache",
  kind: "prompt",
  toolsHint: [],
  toolUrnsHint: [],
  createdAt: new Date("2026-01-01T00:00:00Z"),
  updatedAt: new Date("2026-01-01T00:00:00Z"),
};

function makeToolset(tools: Tool[]): Toolset {
  return {
    id: "toolset-1",
    slug: "my-server",
    name: "My Server",
    toolUrns: tools.map((tool) => tool.toolUrn),
    tools,
    rawTools: tools,
  } as unknown as Toolset;
}

function renderTab(tools: Tool[]): void {
  const toolset = makeToolset(tools);
  mocks.fullToolset = toolset;
  const queryClient = new QueryClient();
  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <HostedToolsTab toolset={toolset} inspectHref="/inspect" />
      </TooltipProvider>
    </QueryClientProvider>,
  );
}

describe("HostedToolsTab permissions", () => {
  afterEach(() => {
    cleanup();
    mocks.grants = [];
    mocks.fullToolset = undefined;
    vi.clearAllMocks();
  });

  it("hides non-prompt global override actions for server-scoped mcp:write + project:write while keeping add/remove", () => {
    mocks.grants = [
      {
        scope: "mcp:write",
        subScopes: ["mcp:read"],
        selectors: [
          {
            resourceId: "toolset-1",
            resourceKind: "mcp",
            projectId: "project-1",
          },
        ],
      },
      {
        scope: "project:write",
        subScopes: ["project:read"],
        selectors: [{ resourceId: "project-1", resourceKind: "project" }],
      },
    ];

    renderTab([httpTool]);

    expect(screen.getByRole("button", { name: /Add tools/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Remove" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Edit name" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Edit description" }),
    ).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Edit annotations" }),
    ).toBeNull();
    expect(screen.queryByRole("button", { name: "Edit tags" })).toBeNull();
  });

  it("shows prompt description editing for a project writer without server write, without add/remove or rename", () => {
    mocks.grants = [
      {
        scope: "mcp:read",
        subScopes: [],
        selectors: [
          {
            resourceId: "toolset-1",
            resourceKind: "mcp",
            projectId: "project-1",
          },
        ],
      },
      {
        scope: "project:write",
        subScopes: ["project:read"],
        selectors: [{ resourceId: "project-1", resourceKind: "project" }],
      },
    ];

    renderTab([httpTool, promptTool]);

    expect(screen.queryByRole("button", { name: /Add tools/i })).toBeNull();
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.queryByRole("button", { name: "Remove" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Edit name" })).toBeNull();
    expect(
      screen.getByRole("button", { name: "Edit description" }),
    ).toBeTruthy();
    expect(screen.getAllByTestId("row-actions")).toHaveLength(1);
  });

  it("shows global override actions when the caller holds collection-wide mcp:write on the project", () => {
    mocks.grants = [
      {
        scope: "mcp:write",
        subScopes: ["mcp:read"],
        selectors: [
          { resourceId: "*", resourceKind: "mcp", projectId: "project-1" },
        ],
      },
    ];

    renderTab([httpTool]);

    expect(screen.getByRole("button", { name: /Add tools/i })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Edit name" })).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Edit description" }),
    ).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Edit annotations" }),
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: "Edit tags" })).toBeTruthy();
  });
});
