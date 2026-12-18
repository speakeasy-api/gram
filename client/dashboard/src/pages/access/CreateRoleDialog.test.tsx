import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { TooltipProvider } from "@/components/ui/Tooltip";

import { CreateRoleDialog } from "./CreateRoleDialog";
import type { Role } from "@gram/client/models/components/role.js";

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  authClients: [] as {
    id: string;
    name: string;
    clientType: string;
    enabled: boolean;
    servers: { id: string; projectId: string; name?: string }[];
  }[],
  create: vi.fn(),
  update: vi.fn(),
  refetchScopes: vi.fn(),
  scopesState: "ready" as "ready" | "loading" | "error",
  scimEnabled: false,
  /** Projects beyond Default, which have no MCP servers. */
  extraProjects: [] as { id: string; name: string; slug: string }[],
  /** Additional scope definitions for tests needing paired View/Manage scopes. */
  extraScopes: [] as Array<{
    slug: string;
    resourceType: string;
    category: string;
    visibility: string;
    label?: string;
    description?: string;
    sensitive?: boolean;
    subScopes?: string[];
    exclusionScope?: string;
  }>,
  members: [] as {
    id: string;
    name: string;
    email: string;
    roleIds: string[];
    groups?: string[];
  }[],
  mappings: {
    groups: [] as { id: string; name: string; memberCount: number }[],
    attributes: [] as { key: string; value: string; memberCount: number }[],
    mappings: [] as {
      id: string;
      sourceKind: "group" | "attribute";
      roleUrn: string;
      directoryGroupId?: string;
    }[],
  },
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({
    projects: [
      { id: "project-a", name: "Default", slug: "default" },
      ...mocks.extraProjects,
    ],
    scimEnabled: mocks.scimEnabled,
  }),
}));
vi.mock("@gram/client/react-query/agents.js", () => ({
  queryKeyAgents: () => ["agents"],
}));
vi.mock("@/lib/useAllAuthClients", () => ({
  useAllAuthClients: () => ({
    data: mocks.authClients,
    isError: false,
    refetch: vi.fn(),
  }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({ agents: { list: mocks.list } }),
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({ data: { members: mocks.members } }),
  invalidateAllMembers: vi.fn(),
}));
vi.mock("@gram/client/react-query/directoryRoleMappings.js", () => ({
  useDirectoryRoleMappings: () => ({
    data: mocks.mappings,
    isPending: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));
vi.mock("@gram/client/react-query/listScopes.js", async () => {
  // Descriptions the editor must show verbatim come from the served catalogue.
  const served = (await import("./listScopes.fixture.json")).default.scopes;
  const capture = served.find((scope) => scope.slug === "org:hooks_ingest")!;
  const servedDescription = (slug: string) =>
    served.find((scope) => scope.slug === slug)?.description;
  return {
    useListScopes: () => ({
      isLoading: mocks.scopesState === "loading",
      isError: mocks.scopesState === "error",
      refetch: mocks.refetchScopes,
      data:
        mocks.scopesState !== "ready"
          ? undefined
          : {
              scopes: [
                {
                  slug: "org:read",
                  resourceType: "org",
                  category: "org",
                  visibility: "user_visible",
                  label: "Read organization",
                },
                {
                  slug: "project:read",
                  resourceType: "project",
                  category: "project",
                  visibility: "user_visible",
                  description: "Read projects",
                  exclusionScope: "project:blocked_read",
                },
                {
                  slug: "inference:execute",
                  resourceType: "inference",
                  category: "inference",
                  visibility: "user_visible",
                  label: "Run inference",
                  description:
                    "Call the inference API in the selected projects.",
                },
                {
                  slug: "log:read",
                  resourceType: "project",
                  category: "log",
                  visibility: "user_visible",
                  label: "View tool logs",
                  description: servedDescription("log:read"),
                  sensitive: true,
                  subScopes: [],
                },
                ...(["connect", "read", "write"] as const).map((action) => ({
                  slug: `mcp:${action}`,
                  resourceType: "mcp",
                  category: "mcp",
                  visibility: "user_visible",
                  exclusionScope: `mcp:blocked_${action}`,
                  description: servedDescription(`mcp:${action}`),
                  // As the server lists them: Manage includes View, and
                  // neither includes Connect.
                  subScopes: action === "write" ? ["mcp:read"] : [],
                })),
                {
                  slug: capture.slug,
                  label: capture.label,
                  description: capture.description,
                  resourceType: capture.resource_type,
                  category: capture.category,
                  visibility: capture.visibility,
                },
                ...mocks.extraScopes,
              ],
            },
    }),
  };
});
vi.mock("@gram/client/react-query/createRole.js", () => ({
  useCreateRoleMutation: () => ({ mutate: mocks.create, isPending: false }),
}));
vi.mock("@gram/client/react-query/updateRole.js", () => ({
  useUpdateRoleMutation: () => ({ mutate: mocks.update, isPending: false }),
}));
vi.mock("@gram/client/react-query/metaMcpMembers.js", () => ({
  useMetaMcpMembers: () => ({
    data: {
      members: [
        {
          id: "mem-1",
          mcpServerId: "server-a",
          mcpServerName: "GitHub",
          sortOrder: 0,
        },
        {
          id: "mem-2",
          mcpServerId: "server-b",
          mcpServerName: "Linear",
          sortOrder: 1,
        },
      ],
    },
    isPending: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));
vi.mock("./useOrgMcpServers", () => ({
  useOrgMcpServers: () => ({
    groups: [
      {
        projectId: "project-a",
        projectName: "Default",
        servers: [
          { id: "server-a", name: "GitHub", slug: "github" },
          { id: "server-b", name: "Linear", slug: "linear" },
          { id: "gateway-a", name: "Team", slug: "", gateway: true },
        ],
      },
    ],
    settled: true,
    isError: false,
    refetch: vi.fn(),
  }),
}));
vi.mock("./useServerTools", () => ({
  useServerTools: () => ({
    status: "ready",
    tools: [
      {
        id: "tool-a",
        name: "list_issues",
        type: "http",
        annotations: { readOnlyHint: true },
      },
      {
        id: "tool-b",
        name: "delete_branch",
        type: "http",
        annotations: { destructiveHint: true },
      },
    ],
  }),
}));
vi.mock("./GrantRuleDrawerContent", () => ({
  GrantRuleDrawerContent: ({
    onChangeSelectors,
  }: {
    onChangeSelectors: (
      selectors: Array<{ resourceKind: string; resourceId: string }>,
    ) => void;
  }) => (
    <button
      onClick={() =>
        onChangeSelectors([
          { resourceKind: "project", resourceId: "project-a" },
        ])
      }
    >
      Select project A
    </button>
  ),
}));

const role: Role = {
  id: "role-test",
  name: "Test role",
  description: "Original description",
  agentIds: ["agent-test"],
  grants: [],
  isSystem: false,
  memberCount: 0,
  principalUrn: "test-role",
  slug: "test-role",
  createdAt: new Date(),
  updatedAt: new Date(),
};
function renderEditor(
  editingRole?: Role,
  confirmAssignmentFor?: string,
  extra: Partial<React.ComponentProps<typeof CreateRoleDialog>> = {},
) {
  const client = new QueryClient();
  const tree = (role?: Role) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <TooltipProvider>
          <CreateRoleDialog
            open
            onOpenChange={vi.fn<(open: boolean) => void>()}
            editingRole={role}
            confirmAssignmentFor={confirmAssignmentFor}
            presentation="page"
            {...extra}
          />
        </TooltipProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const result = render(tree(editingRole));
  return {
    client,
    ...result,
    /** The roles list refreshed: the same editor, handed the role as stored
     *  now. */
    reread: (next: Role) => result.rerender(tree(next)),
  };
}
/** Switch to a top-level tab in the role editor. */
function openSection(
  title:
    | "Platform Access"
    | "MCP Access"
    | "Credentials"
    | "Exclusions"
    | "Assigned to",
) {
  const trigger = screen.getByRole("tab", {
    name: new RegExp(`^${title}`, "i"),
  });
  fireEvent.mouseDown(trigger, { button: 0 });
  fireEvent.click(trigger);
}

/** Ensure Platform access is active (all four groups render in one scroll). */
function openPlatformTab(
  _tab: "Organization" | "Projects" | "Agents" | "Activity",
) {
  openSection("Platform Access");
}

/** Open the template picker dialog via "Start from another role". */
function openTemplatePicker() {
  fireEvent.click(
    screen.getByRole("button", { name: "Start from another role" }),
  );
}

/** Unfold a project in the MCP grid (opening MCP Access first). */
function openProject(name: string) {
  openSection("MCP Access");
  const toggle = screen
    .getAllByRole("button", { name: new RegExp(`^${name}\\b`) })
    .find((button) => button.getAttribute("aria-expanded") === "false");
  if (!toggle) throw new Error(`No collapsed project row named ${name}`);
  fireEvent.click(toggle);
}

/** Toggle a single-permission platform switch on its tab. */
function togglePlatformSwitch(
  tab: "Organization" | "Projects" | "Agents" | "Activity",
  label: string,
) {
  openPlatformTab(tab);
  fireEvent.click(screen.getByRole("switch", { name: label }));
}

/** Choose in a platform row's access picker: a level, or a project to tick. */
function chooseAccess(row: string, option: string) {
  fireEvent.click(accessMenu(row));
  const picker = within(screen.getByRole("dialog", { name: row }));
  fireEvent.click(
    picker.queryByRole("radio", { name: option }) ??
      picker.getByRole("checkbox", { name: option }),
  );
}

function accessMenu(row: string) {
  return screen.getByRole("button", { name: new RegExp(`^${row}: `) });
}

type SubmitLabel = "Save role" | "Create role";
function submit(label: SubmitLabel) {
  fireEvent.click(screen.getByRole("button", { name: label }));
}
/** The lines behind the save bar's "N unsaved changes". */
function listedChanges(): (string | null)[] {
  fireEvent.click(screen.getByRole("button", { name: /unsaved change/ }));
  const list = within(screen.getByRole("dialog", { name: "What changed" }));
  return list.getAllByRole("listitem").map((li) => li.textContent);
}
afterEach(cleanup);
beforeEach(() => {
  vi.clearAllMocks();
  mocks.scopesState = "ready";
  mocks.scimEnabled = false;
  mocks.extraProjects = [];
  mocks.extraScopes = [];
  mocks.members = [];
  // agents.list is paginated: it resolves to pages, which the dialog drains.
  mocks.list.mockResolvedValue([{ result: { items: [] } }]);
  mocks.mappings = { groups: [], attributes: [], mappings: [] };
});
it("shows top-level tabs in the agreed order, and keeps counts in the tab header", () => {
  renderEditor();
  const tabs = screen.getAllByRole("tab").map((t) => t.textContent);
  expect(tabs).toEqual([
    "Platform access",
    "MCP access",
    "Credentials",
    "Exclusions",
    "Assigned to",
  ]);
  expect(screen.getByText("No platform permissions")).toBeTruthy();
});

it("omits the Assigned to tab when hideAssignments is set", () => {
  renderEditor(undefined, undefined, { hideAssignments: true });
  expect(screen.queryByRole("tab", { name: /^Assigned to/ })).toBeNull();
});

it("shows an All servers top row for org-wide MCP grants without dumping them in Other rules", () => {
  renderEditor({
    ...role,
    grants: [{ scope: "mcp:read" }],
  });
  openSection("MCP Access");
  expect(screen.getByText("All servers")).toBeTruthy();
  expect(
    screen
      .getByRole("button", { name: "View all servers" })
      .getAttribute("aria-pressed"),
  ).toBe("true");
  expect(screen.queryByText("Other rules")).toBeNull();
});

it("shows a quiet deleted-server notice when a stored MCP rule names a removed server", () => {
  renderEditor({
    ...role,
    grants: [
      {
        scope: "mcp:connect",
        selectors: [
          {
            resourceKind: "mcp",
            resourceId: "server-deleted",
            projectId: "project-a",
          },
        ],
      },
    ],
  });
  openSection("MCP Access");
  expect(
    screen.getByText("1 rule names a server that was deleted"),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Remove" }));
  expect(
    screen.queryByText("1 rule names a server that was deleted"),
  ).toBeNull();
});

it("starts every project collapsed inside MCP Access, Default included", () => {
  renderEditor();
  openSection("MCP Access");
  expect(screen.getByRole("button", { name: "Connect Default" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Connect GitHub" })).toBeNull();
  openProject("Default");
  expect(screen.getByRole("button", { name: "Connect GitHub" })).toBeTruthy();
});

it("does not offer expand on a project with no servers or gateways", () => {
  mocks.extraProjects = [
    { id: "project-empty", name: "Empty Project", slug: "empty-project" },
  ];
  renderEditor();
  openSection("MCP Access");
  expect(screen.getByText("Empty Project")).toBeTruthy();
  expect(screen.queryByRole("button", { name: /^Empty Project/ })).toBeNull();
  expect(
    screen
      .getByRole("button", { name: /^Default/ })
      .getAttribute("aria-expanded"),
  ).toBe("false");
});

describe("a long project list", () => {
  const projectRow = (name: string) =>
    screen.queryByRole("button", { name: `Connect ${name}` });

  it("lists the first projects and folds the rest behind a control", () => {
    mocks.extraProjects = Array.from({ length: 14 }, (_, i) => ({
      id: `project-${i + 1}`,
      name: `Project ${i + 1}`,
      slug: `project-${i + 1}`,
    }));
    renderEditor();
    openSection("MCP Access");
    expect(projectRow("Default")).toBeTruthy();
    expect(projectRow("Project 9")).toBeTruthy();
    expect(projectRow("Project 10")).toBeNull();
    expect(projectRow("Project 14")).toBeNull();

    fireEvent.click(
      screen.getByRole("button", { name: "Show 5 more projects" }),
    );
    expect(projectRow("Project 14")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("button", { name: "Show fewer projects" }),
    );
    expect(projectRow("Project 14")).toBeNull();
  });

  it("says how many folded projects carry permissions", () => {
    mocks.extraProjects = Array.from({ length: 14 }, (_, i) => ({
      id: `project-${i + 1}`,
      name: `Project ${i + 1}`,
      slug: `project-${i + 1}`,
    }));
    renderEditor({
      ...role,
      grants: [
        {
          scope: "mcp:connect",
          selectors: [
            { resourceKind: "mcp", resourceId: "*", projectId: "project-12" },
          ],
        },
      ],
    });
    openSection("MCP Access");
    expect(
      screen.getByRole("button", {
        name: "Show 5 more projects (1 with permissions)",
      }),
    ).toBeTruthy();
  });

  it("shows no control while every project fits", () => {
    mocks.extraProjects = Array.from({ length: 9 }, (_, i) => ({
      id: `project-${i + 1}`,
      name: `Project ${i + 1}`,
      slug: `project-${i + 1}`,
    }));
    renderEditor();
    openSection("MCP Access");
    expect(projectRow("Project 9")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /more projects/ })).toBeNull();
  });
});

describe("starting a new role from a template", () => {
  it("fills the editor from the chosen starting point", () => {
    renderEditor();
    openTemplatePicker();
    fireEvent.click(screen.getByRole("button", { name: /^Team reviewer/ }));
    expect(screen.getByText("Started from Team reviewer")).toBeTruthy();
    expect(accessMenu("View tool logs").textContent).toBe("All projects");
    submit("Create role");
    expect(mocks.create.mock.calls[0]![0].request.createRoleForm).toMatchObject(
      {
        name: "Team reviewer",
        grants: expect.arrayContaining([
          { scope: "org:read" },
          { scope: "project:read" },
          { scope: "log:read" },
        ]),
      },
    );
  });

  it("tracks changes since the chosen starting point once a permission changes", () => {
    renderEditor();
    expect(screen.getByText("Started from Blank")).toBeTruthy();
    togglePlatformSwitch("Organization", "Read organization");
    expect(screen.getByText(/1 change since/)).toBeTruthy();
    openTemplatePicker();
    expect(
      screen
        .getByRole("button", { name: /^Blank/ })
        .getAttribute("aria-pressed"),
    ).toBe("false");
  });

  it("asks before a template replaces permissions set by hand", () => {
    renderEditor();
    togglePlatformSwitch("Organization", "Read organization");
    openTemplatePicker();
    fireEvent.click(screen.getByRole("button", { name: /^Team reviewer/ }));
    fireEvent.click(
      within(
        screen.getByRole("dialog", {
          name: "Replace this role's permissions?",
        }),
      ).getByRole("button", { name: "Replace permissions" }),
    );
    expect(accessMenu("View tool logs").textContent).toBe("All projects");
  });

  it("offers Start from another role for an existing role too, with confirmation", () => {
    renderEditor({ ...role, grants: [{ scope: "org:read" }] });
    expect(screen.getByText("Custom permissions")).toBeTruthy();
    openTemplatePicker();
    fireEvent.click(screen.getByRole("button", { name: /^Team reviewer/ }));
    expect(
      screen.getByRole("dialog", {
        name: "Replace this role's permissions?",
      }),
    ).toBeTruthy();
  });
});

describe("role assignment confirmation", () => {
  function confirmAssignment() {
    const confirmation = screen.getByRole("checkbox", {
      name: "Confirm role assignment",
    });
    fireEvent.click(confirmation);
    expect(confirmation.getAttribute("data-state")).toBe("checked");
    return confirmation;
  }

  it("clears an acknowledgement when a cell is toggled", () => {
    renderEditor(undefined, "Denied User");
    fireEvent.change(screen.getByPlaceholderText("e.g., Project Manager"), {
      target: { value: "Reader" },
    });
    togglePlatformSwitch("Organization", "Read organization");

    const confirmation = confirmAssignment();
    fireEvent.click(screen.getByRole("switch", { name: "Read organization" }));

    expect(confirmation.getAttribute("data-state")).toBe("unchecked");
  });

  it("clears an acknowledgement when a rule-editor change is saved", () => {
    renderEditor(undefined, "Denied User");
    fireEvent.change(screen.getByPlaceholderText("e.g., Project Manager"), {
      target: { value: "Reader" },
    });
    openPlatformTab("Projects");
    chooseAccess("Run inference", "All projects");

    const confirmation = confirmAssignment();
    chooseAccess("Run inference", "Default");

    expect(confirmation.getAttribute("data-state")).toBe("unchecked");
  });
});

describe("agent assignment", () => {
  it("reads every agent page and shows the picker", async () => {
    // Two pages: a picker that drained only the first would still look
    // healthy with one, and dropping an agent from it is silent.
    mocks.list.mockResolvedValue([
      {
        result: {
          items: [
            { id: "agent_first", name: "First agent", lifecycle: "active" },
          ],
        },
      },
      {
        result: {
          items: [
            { id: "agent_second", name: "Second agent", lifecycle: "active" },
          ],
        },
      },
    ]);
    renderEditor();
    await waitFor(() => expect(mocks.list).toHaveBeenCalled());
    openSection("Assigned to");
    expect(await screen.findByText("First agent")).toBeTruthy();
    expect(screen.getByText("Second agent")).toBeTruthy();
  });

  it("shows the empty state when the organization has no agents", async () => {
    const { client } = renderEditor();
    await waitFor(() => expect(mocks.list).toHaveBeenCalled());
    // The picker renders this same message while the query is still in
    // flight, so an assertion made now would pass without the fetch
    // resolving at all. Wait for the empty page to land first.
    await waitFor(() => expect(client.isFetching()).toBe(0));
    openSection("Assigned to");
    expect(
      screen.getByText("No agents in this organization yet."),
    ).toBeTruthy();
  });
  it("keeps an edited role's existing agents when nothing about them changes", () => {
    renderEditor(role);
    fireEvent.change(
      screen.getByPlaceholderText("Describe what this role can do..."),
      { target: { value: "Updated description" } },
    );
    submit("Save role");
    expect(mocks.update).toHaveBeenCalledOnce();
    const form = mocks.update.mock.calls[0]![0].request.updateRoleForm;
    expect(form.description).toBe("Updated description");
    expect(form.agentIds).toEqual(["agent-test"]);
  });
  it("creates a role without agent assignments when none are selected", () => {
    renderEditor();
    fireEvent.change(screen.getByPlaceholderText("e.g., Project Manager"), {
      target: { value: "Test role" },
    });
    togglePlatformSwitch("Organization", "Read organization");
    submit("Create role");
    expect(mocks.create).toHaveBeenCalledOnce();
    expect(
      mocks.create.mock.calls[0]![0].request.createRoleForm,
    ).not.toHaveProperty("agentIds");
  });
});

// A role imported from the directory can hold a name the form would refuse.
// Leaving it as it is is not an error, and the save does not send it back.
describe("a saved name the form would not accept", () => {
  const imported = { ...role, name: "Ops (EMEA)" };
  it("shows no error and saves without resending the name", () => {
    renderEditor(imported);
    expect(screen.queryByText(/Use only letters, numbers/)).toBeNull();
    fireEvent.change(
      screen.getByPlaceholderText("Describe what this role can do..."),
      { target: { value: "Updated description" } },
    );
    submit("Save role");
    const form = mocks.update.mock.calls[0]![0].request.updateRoleForm;
    expect(form).not.toHaveProperty("name");
    expect(form.description).toBe("Updated description");
  });
  it("checks the name once it is changed", () => {
    renderEditor(imported);
    fireEvent.change(screen.getByDisplayValue("Ops (EMEA)"), {
      target: { value: "Ops (APAC)" },
    });
    expect(screen.getByText(/Use only letters, numbers/)).toBeTruthy();
  });
});
describe("while the permission catalogue is unavailable", () => {
  // Grants are written against the catalogue, so nothing saves before it loads.
  function createButton(): HTMLButtonElement {
    return screen.getByRole("button", {
      name: "Create role",
    }) as HTMLButtonElement;
  }

  it("keeps the save disabled while the catalogue loads", () => {
    mocks.scopesState = "loading";
    renderEditor();
    fireEvent.change(screen.getByPlaceholderText("e.g., Project Manager"), {
      target: { value: "Reader" },
    });
    expect(createButton().disabled).toBe(true);
    fireEvent.click(createButton());
    expect(mocks.create).not.toHaveBeenCalled();
  });

  it("says why the save is disabled after the catalogue failed to load", () => {
    mocks.scopesState = "error";
    renderEditor();
    fireEvent.change(screen.getByPlaceholderText("e.g., Project Manager"), {
      target: { value: "Reader" },
    });
    expect(createButton().disabled).toBe(true);
    expect(
      screen.getByText(
        "Failed to load permissions, so the role can’t be saved yet.",
      ),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(mocks.refetchScopes).toHaveBeenCalledOnce();
  });
});

describe("a role pre-filled from an access request", () => {
  function createdGrants() {
    submit("Create role");
    expect(mocks.create).toHaveBeenCalledOnce();
    return mocks.create.mock.calls[0]![0].request.createRoleForm.grants;
  }

  it("limits the permission to the requested server", () => {
    renderEditor(undefined, undefined, {
      defaultName: "Connect to GitHub",
      defaultScopes: ["mcp:connect"],
      defaultResource: { resourceId: "server-a", projectId: "project-a" },
    });
    expect(createdGrants()).toEqual([
      {
        scope: "mcp:connect",
        selectors: [{ resourceKind: "mcp", resourceId: "server-a" }],
      },
    ]);
  });

  it("limits a project permission to the requested project", () => {
    renderEditor(undefined, undefined, {
      defaultName: "Read the project",
      defaultScopes: ["project:read"],
      defaultResource: { projectId: "project-a" },
    });
    expect(createdGrants()).toEqual([
      {
        scope: "project:read",
        selectors: [{ resourceKind: "project", resourceId: "project-a" }],
      },
    ]);
  });

  it("stays unrestricted when no resource was requested", () => {
    renderEditor(undefined, undefined, {
      defaultName: "View organization",
      defaultScopes: ["org:read"],
      defaultResource: { resourceId: "org-a" },
    });
    expect(createdGrants()).toEqual([{ scope: "org:read" }]);
  });
});

describe("who holds the role under directory sync", () => {
  beforeEach(() => {
    mocks.scimEnabled = true;
    mocks.mappings = {
      groups: [{ id: "g-data", name: "Data Analytics", memberCount: 14 }],
      attributes: [],
      mappings: [
        {
          id: "map-1",
          sourceKind: "group",
          roleUrn: role.principalUrn,
          directoryGroupId: "g-data",
        },
      ],
    };
  });

  it("shows the groups that give out the role in place of a member picker", () => {
    renderEditor(role);
    openSection("Assigned to");
    expect(screen.getByText("Data Analytics")).toBeTruthy();
    expect(screen.getByText("14 users")).toBeTruthy();
    expect(screen.queryByPlaceholderText("Search people")).toBeNull();
    expect(
      screen
        .getByRole("link", { name: "Manage on IDP and SSO →" })
        .getAttribute("href"),
    ).toBe("/org/identity");
  });

  it("says so when nothing gives out the role", () => {
    mocks.mappings.mappings = [];
    renderEditor(role);
    openSection("Assigned to");
    expect(
      screen.getByText("No directory group gives out this role"),
    ).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Map a group" }).getAttribute("href"),
    ).toBe("/org/identity");
  });

  it("points a new role at mapping once it exists", () => {
    renderEditor();
    openSection("Assigned to");
    expect(screen.getByRole("link", { name: "IDP and SSO" })).toBeTruthy();
    expect(screen.queryByPlaceholderText("Search people")).toBeNull();
  });
});

describe("saving from the footer", () => {
  it("lists each unsaved change, and as many as it counts", () => {
    renderEditor(role);
    expect(screen.getByText("No changes")).toBeTruthy();
    fireEvent.change(
      screen.getByPlaceholderText("Describe what this role can do..."),
      { target: { value: "Updated description" } },
    );
    togglePlatformSwitch("Organization", "Read organization");
    expect(
      screen.getByRole("button", { name: "2 unsaved changes" }),
    ).toBeTruthy();
    const lines = listedChanges();
    expect(lines).toHaveLength(2);
    expect(lines).toContain("Description updated");
    expect(mocks.update).not.toHaveBeenCalled();
  });

  it("saves the session capture permission as the existing ingestion grant", () => {
    renderEditor(role);
    togglePlatformSwitch("Activity", "Send agent session data");
    submit("Save role");
    expect(
      mocks.update.mock.calls[0]![0].request.updateRoleForm.addGrants,
    ).toEqual([{ scope: "org:hooks_ingest", selectors: undefined }]);
  });

  it("saves in one click, sensitive access included", () => {
    renderEditor(role);
    openPlatformTab("Activity");
    chooseAccess("View tool logs", "All projects");
    submit("Save role");
    expect(mocks.update).toHaveBeenCalledOnce();
    expect(
      mocks.update.mock.calls[0]![0].request.updateRoleForm.addGrants,
    ).toEqual([{ scope: "log:read", selectors: undefined }]);
  });

  it("saves new holders", () => {
    mocks.members = [
      {
        id: "member-1",
        name: "Ada Lovelace",
        email: "ada@example.com",
        roleIds: [],
      },
    ];
    renderEditor({ ...role, grants: [{ scope: "log:read" }] });
    openSection("Assigned to");
    fireEvent.click(screen.getByText("Ada Lovelace"));
    expect(listedChanges()).toEqual(["Assign 1 member"]);
    submit("Save role");
    const form = mocks.update.mock.calls[0]![0].request.updateRoleForm;
    expect(form.memberIds).toEqual(["member-1"]);
    expect(form.addGrants ?? []).toEqual([]);
  });

  it("keeps grants the role gained meanwhile when it is read again before saving", () => {
    const { reread } = renderEditor(role);
    openPlatformTab("Activity");
    chooseAccess("View tool logs", "All projects");
    const linear = [{ resourceKind: "mcp" as const, resourceId: "server-b" }];
    reread({ ...role, grants: [{ scope: "mcp:connect", selectors: linear }] });
    submit("Save role");
    const form = mocks.update.mock.calls[0]![0].request.updateRoleForm;
    expect(form.addGrants).toEqual([
      { scope: "log:read", selectors: undefined },
    ]);
    expect(form.removeGrants ?? []).toEqual([]);
  });

  it("syncs toggles and footer back to No changes when toggling Manage off and back on with stored View + Manage", () => {
    mocks.extraScopes = [
      {
        slug: "org:admin",
        resourceType: "org",
        category: "org",
        visibility: "user_visible",
        label: "Manage organization",
        subScopes: ["org:read"],
        exclusionScope: "org:blocked_admin",
      },
      {
        slug: "project:write",
        resourceType: "project",
        category: "project",
        visibility: "user_visible",
        label: "Manage projects",
        subScopes: ["project:read"],
        exclusionScope: "project:blocked_write",
      },
    ];
    renderEditor({
      ...role,
      grants: [
        { scope: "org:read" },
        { scope: "org:admin" },
        { scope: "project:read" },
        { scope: "project:write" },
      ],
    });
    expect(screen.getByText("No changes")).toBeTruthy();

    // Toggle Manage Organization off, then back on.
    const manageOrg = screen.getByRole("switch", {
      name: "Manage Organization",
    });
    const viewOrg = screen.getByRole("switch", { name: "View Organization" });
    fireEvent.click(manageOrg);
    expect(manageOrg.getAttribute("aria-checked")).toBe("false");
    expect(viewOrg.getAttribute("aria-checked")).toBe("true");
    expect(
      screen.getByRole("button", { name: "1 unsaved change" }),
    ).toBeTruthy();

    fireEvent.click(manageOrg);
    expect(manageOrg.getAttribute("aria-checked")).toBe("true");
    expect(viewOrg.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("No changes")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Reset" })).toBeNull();
    expect(
      screen
        .getByRole("button", { name: "Save role" })
        .hasAttribute("disabled"),
    ).toBe(true);

    // Clear Manage Projects and View Projects, then restore Manage Projects.
    chooseAccess("Manage Projects", "No access");
    chooseAccess("View Projects", "No access");
    expect(
      screen.getByRole("button", { name: "1 unsaved change" }),
    ).toBeTruthy();
    chooseAccess("Manage Projects", "All projects");
    expect(accessMenu("Manage Projects").textContent).toBe("All projects");
    expect(accessMenu("View Projects").textContent).toBe("All projects");
    expect(screen.getByText("No changes")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Reset" })).toBeNull();
    expect(
      screen
        .getByRole("button", { name: "Save role" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  it("resets toggles, credentials, template banner, and footer changes together on Reset", () => {
    mocks.extraScopes = [
      {
        slug: "org:admin",
        resourceType: "org",
        category: "org",
        visibility: "user_visible",
        label: "Manage organization",
        subScopes: ["org:read"],
        exclusionScope: "org:blocked_admin",
      },
    ];
    renderEditor({
      ...role,
      grants: [
        { scope: "org:read" },
        { scope: "org:admin" },
        {
          scope: "mcp:auth",
          selectors: [{ resourceKind: "mcp_auth_client", resourceId: "*" }],
        },
      ],
    });
    expect(screen.getByText("Custom permissions")).toBeTruthy();
    expect(screen.getByText("No changes")).toBeTruthy();

    // Replace permissions with Blank via "Start from another role".
    openTemplatePicker();
    fireEvent.click(screen.getByRole("button", { name: /^Blank/ }));
    fireEvent.click(
      within(
        screen.getByRole("dialog", {
          name: "Replace this role's permissions?",
        }),
      ).getByRole("button", { name: "Replace permissions" }),
    );

    expect(screen.getByText("Started from Blank")).toBeTruthy();
    expect(
      screen
        .getByRole("switch", { name: "Manage Organization" })
        .getAttribute("aria-checked"),
    ).toBe("false");
    openSection("Credentials");
    expect(
      screen
        .getByRole("button", { name: "Use All credentials" })
        .getAttribute("aria-pressed"),
    ).toBe("false");
    expect(screen.getByRole("button", { name: /unsaved change/ })).toBeTruthy();

    // Reset puts toggles, credentials, top banner, and footer back in sync.
    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    expect(screen.getByText("Custom permissions")).toBeTruthy();
    expect(screen.queryByText(/Started from Blank/)).toBeNull();
    expect(screen.getByText("No changes")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Reset" })).toBeNull();
    expect(
      screen
        .getByRole("button", { name: "Save role" })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(
      screen
        .getByRole("button", { name: "Use All credentials" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
    openPlatformTab("Organization");
    expect(
      screen
        .getByRole("switch", { name: "Manage Organization" })
        .getAttribute("aria-checked"),
    ).toBe("true");
  });

  it("clears credentials and unsaved changes when resetting a new role to Blank", () => {
    renderEditor();
    togglePlatformSwitch("Organization", "Read organization");
    openSection("Credentials");
    fireEvent.click(
      screen.getByRole("button", { name: "Use All credentials" }),
    );
    expect(
      screen.getByRole("button", { name: "2 unsaved changes" }),
    ).toBeTruthy();

    openTemplatePicker();
    fireEvent.click(screen.getByRole("button", { name: /^Blank/ }));
    fireEvent.click(
      within(
        screen.getByRole("dialog", {
          name: "Replace this role's permissions?",
        }),
      ).getByRole("button", { name: "Replace permissions" }),
    );

    expect(
      screen
        .getByRole("button", { name: "Use All credentials" })
        .getAttribute("aria-pressed"),
    ).toBe("false");
    expect(screen.getByText("No changes")).toBeTruthy();
  });
});

describe("the access grid", () => {
  function show(editingRole: Parameters<typeof renderEditor>[0]) {
    renderEditor(editingRole);
    openProject("Default");
  }

  function savedForm() {
    submit("Save role");
    expect(mocks.update).toHaveBeenCalledOnce();
    return mocks.update.mock.calls[0]![0].request.updateRoleForm;
  }

  it("grants one level on one server", () => {
    show(role);
    fireEvent.click(screen.getByRole("button", { name: "Manage GitHub" }));
    expect(
      screen
        .getByRole("button", { name: "Connect GitHub" })
        .getAttribute("aria-pressed"),
    ).toBe("false");
    expect(savedForm().addGrants).toEqual([
      {
        scope: "mcp:write",
        selectors: [{ resourceKind: "mcp", resourceId: "server-a" }],
      },
    ]);
  });

  it("narrows tools by annotation and individual tools inside the server detail panel", () => {
    show({
      ...role,
      grants: [
        {
          scope: "mcp:connect",
          selectors: [{ resourceKind: "mcp", resourceId: "server-a" }],
        },
      ],
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Show details for GitHub" }),
    );
    // Switch from All tools to Choose; Connect stays ticked while picking tools.
    fireEvent.click(screen.getByRole("button", { name: "Choose" }));
    expect(
      screen
        .getByRole("button", { name: "Connect GitHub" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
    // Tick Read-only annotation: list_issues is covered and becomes checked + disabled.
    fireEvent.click(screen.getByRole("button", { name: "Read-only" }));
    const listIssues = screen.getByRole("checkbox", { name: "list_issues" });
    expect(listIssues.getAttribute("data-state")).toBe("checked");
    expect(listIssues.hasAttribute("disabled")).toBe(true);
    // Add delete_branch as an extra individual tool.
    fireEvent.click(screen.getByRole("checkbox", { name: "delete_branch" }));
    expect(screen.getByText("2 of 2 reachable")).toBeTruthy();

    const form = savedForm();
    expect(form.addGrants).toEqual([
      {
        scope: "mcp:connect",
        selectors: [
          {
            resourceKind: "mcp",
            resourceId: "server-a",
            disposition: "read_only",
          },
          {
            resourceKind: "mcp",
            resourceId: "server-a",
            tool: "delete_branch",
          },
        ],
      },
    ]);
  });

  it("switches a server's upstream credential from inside its detail panel", () => {
    mocks.authClients = [
      {
        id: "cred-gh",
        name: "gh-oauth",
        clientType: "remote_session",
        enabled: true,
        servers: [{ id: "server-a", projectId: "project-a", name: "GitHub" }],
      },
    ];
    try {
      show({
        ...role,
        grants: [
          {
            scope: "mcp:connect",
            selectors: [{ resourceKind: "mcp", resourceId: "server-a" }],
          },
        ],
      });
      // Warning icon shows on the MCP access tab when a reachable server has no usable credential.
      expect(screen.getByLabelText("Needs attention")).toBeTruthy();
      fireEvent.click(
        screen.getByRole("button", { name: "Show details for GitHub" }),
      );
      fireEvent.click(
        screen.getByRole("switch", { name: "Use gh-oauth on GitHub" }),
      );
      expect(screen.queryByLabelText("Needs attention")).toBeNull();
      const form = savedForm();
      expect(form.addGrants).toEqual([
        {
          scope: "mcp:auth",
          selectors: [
            {
              resourceKind: "mcp_auth_client",
              resourceId: "cred-gh",
              clientType: "remote_session",
              connectionOwner: "$represented_user",
            },
          ],
        },
      ]);
    } finally {
      mocks.authClients = [];
    }
  });

  it("ticks every server under a project, and lets one server be left out", () => {
    show(role);
    const pressed = (name: string) =>
      screen.getByRole("button", { name }).getAttribute("aria-pressed");
    fireEvent.click(screen.getByRole("button", { name: "Connect Default" }));
    expect(pressed("Connect Default")).toBe("true");
    expect(pressed("Connect GitHub")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "Connect GitHub" }));
    expect(pressed("Connect GitHub")).toBe("false");
    expect(pressed("Connect Linear")).toBe("true");
    expect(savedForm().addGrants).toEqual([
      {
        scope: "mcp:connect",
        selectors: [{ resourceKind: "mcp", resourceId: "server-b" }],
      },
    ]);
  });

  it("shows a block the role stores without a grant beside it", () => {
    show({
      ...role,
      grants: [
        {
          scope: "mcp:blocked_connect",
          selectors: [{ resourceKind: "mcp", resourceId: "server-b" }],
        },
      ],
    });
    expect(
      screen.getByRole("button", { name: "Connect Linear, blocked" }),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("button", { name: "View Linear" })
        .getAttribute("aria-pressed"),
    ).toBe("false");
  });

  it("adds an annotation exclusion from the Exclusions section once acknowledged", () => {
    renderEditor({
      ...role,
      grants: [
        {
          scope: "mcp:connect",
          selectors: [{ resourceKind: "mcp", resourceId: "server-a" }],
        },
      ],
    });
    openSection("Exclusions");
    fireEvent.click(screen.getByRole("button", { name: "Add exclusion" }));
    const sheet = within(screen.getByRole("dialog", { name: "Add exclusion" }));
    // Destructive tools on Every server is preselected by default.
    const submit = sheet.getByRole("button", { name: "Add exclusion" });
    expect(submit.hasAttribute("disabled")).toBe(true);
    fireEvent.click(sheet.getByRole("checkbox"));
    expect(submit.hasAttribute("disabled")).toBe(false);
    fireEvent.click(submit);

    const table = within(screen.getByRole("table", { name: "Exclusions" }));
    expect(table.getByText("Destructive tools")).toBeTruthy();
    expect(table.getByText("every server")).toBeTruthy();
    expect(screen.getByText("1 exclusion")).toBeTruthy();

    const form = savedForm();
    expect(form.addGrants).toEqual([
      {
        scope: "mcp:blocked_connect",
        selectors: [
          {
            resourceKind: "mcp",
            resourceId: "*",
            disposition: "destructive",
          },
        ],
      },
    ]);
  });

  it("saves an untouched grid without changing any grant", () => {
    show({
      ...role,
      grants: [
        { scope: "mcp:connect" },
        {
          scope: "mcp:read",
          selectors: [{ resourceKind: "mcp", resourceId: "*", tool: "search" }],
        },
        {
          scope: "mcp:blocked_write",
          selectors: [{ resourceKind: "mcp", resourceId: "server-b" }],
        },
        { scope: "org:read" },
      ],
    });
    fireEvent.change(screen.getByDisplayValue("Original description"), {
      target: { value: "New description" },
    });
    const form = savedForm();
    expect(form.addGrants ?? []).toEqual([]);
    expect(form.removeGrants ?? []).toEqual([]);
  });

  it("shows a block on a project on each of its servers", () => {
    show({
      ...role,
      grants: [
        {
          scope: "mcp:blocked_connect",
          selectors: [
            { resourceKind: "mcp", resourceId: "*", projectId: "project-a" },
          ],
        },
      ],
    });
    expect(
      screen
        .getByRole("button", { name: "Connect GitHub, blocked" })
        .getAttribute("aria-disabled"),
    ).toBe("true");
  });

  it("keeps a server's own grant clickable under a blocked project", () => {
    show({
      ...role,
      grants: [
        {
          scope: "mcp:blocked_connect",
          selectors: [
            { resourceKind: "mcp", resourceId: "*", projectId: "project-a" },
          ],
        },
        {
          scope: "mcp:connect",
          selectors: [{ resourceKind: "mcp", resourceId: "server-a" }],
        },
      ],
    });
    const use = screen.getByRole("button", { name: "Connect GitHub" });
    expect(use.getAttribute("aria-pressed")).toBe("true");
    expect(use.getAttribute("aria-disabled")).toBe("false");
  });

  it("lets a role that can manage a server be granted Connect on it", () => {
    show({
      ...role,
      grants: [
        {
          scope: "mcp:write",
          selectors: [{ resourceKind: "mcp", resourceId: "server-a" }],
        },
      ],
    });
    expect(
      screen
        .getByRole("button", { name: "View GitHub" })
        .getAttribute("aria-disabled"),
    ).toBe("true");
    const use = screen.getByRole("button", { name: "Connect GitHub" });
    expect(use.getAttribute("aria-pressed")).toBe("false");
    expect(use.getAttribute("aria-disabled")).toBe("false");
  });

  it("shows gateways with Per server Connect, View and Manage, and lists combined servers when opened", () => {
    show({
      ...role,
      grants: [
        {
          scope: "mcp:read",
          selectors: [{ resourceKind: "mcp", resourceId: "gateway-a" }],
        },
        {
          scope: "mcp:connect",
          selectors: [{ resourceKind: "mcp", resourceId: "server-a" }],
        },
      ],
    });
    expect(screen.getByText("Per server")).toBeTruthy();
    expect(
      screen
        .getByRole("button", { name: "View Team gateway" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
    expect(
      screen
        .getByRole("button", { name: "Manage Team gateway" })
        .getAttribute("aria-pressed"),
    ).toBe("false");
    expect(
      screen.queryByRole("button", { name: "Connect Team gateway" }),
    ).toBeNull();

    // Open the gateway row to inspect combined servers and reachability.
    fireEvent.click(screen.getByRole("button", { name: /^Team\s+Gateway/ }));
    expect(screen.getByText("Servers it combines")).toBeTruthy();
    expect(screen.getByText("Reachable")).toBeTruthy();
    expect(screen.getByText("No Connect")).toBeTruthy();
  });

  it("filters MCP rows between All, Servers, and Gateways", () => {
    show(role);
    expect(screen.getByRole("button", { name: "Connect GitHub" })).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "View Team gateway" }),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Gateways" }));
    expect(screen.queryByRole("button", { name: "Connect GitHub" })).toBeNull();
    expect(
      screen.getByRole("button", { name: "View Team gateway" }),
    ).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Servers" }));
    expect(screen.getByRole("button", { name: "Connect GitHub" })).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "View Team gateway" }),
    ).toBeNull();
  });

  it("lists a Connect rule stored on a gateway under Other rules, with its tool", () => {
    show({
      ...role,
      grants: [
        {
          scope: "mcp:connect",
          selectors: [
            { resourceKind: "mcp", resourceId: "gateway-a", tool: "search" },
          ],
        },
      ],
    });
    expect(
      screen.queryByRole("button", { name: "Connect Team gateway" }),
    ).toBeNull();
    const remove = screen.getByRole("button", {
      name: "Remove rule: Allows Connect · Team gateway · the search tool",
    });
    fireEvent.click(remove);
    expect(remove.isConnected).toBe(false);
  });

  it("lists each partial exclusion on a gateway on its own in the Exclusions section", () => {
    renderEditor({
      ...role,
      grants: [
        {
          scope: "mcp:blocked_read",
          selectors: [{ resourceKind: "mcp", resourceId: "gateway-a" }],
        },
        {
          scope: "mcp:blocked_write",
          selectors: [{ resourceKind: "mcp", resourceId: "gateway-a" }],
        },
      ],
    });
    openSection("Exclusions");
    const manage = screen.getByRole("button", {
      name: "Remove exclusion: MCP access · Manage on Team gateway",
    });
    fireEvent.click(manage);
    expect(manage.isConnected).toBe(false);
    expect(
      screen.getByRole("button", {
        name: "Remove exclusion: MCP access · View on Team gateway",
      }),
    ).toBeTruthy();
  });

  it("keeps a gateway's View when Manage on every server is narrowed", () => {
    show({ ...role, grants: [{ scope: "mcp:write" }] });
    fireEvent.click(screen.getByRole("button", { name: "Manage GitHub" }));
    expect(
      screen
        .getByRole("button", { name: "View Team gateway" })
        .getAttribute("aria-disabled"),
    ).toBe("true");
  });

  it("marks what a project row passes down to its servers", () => {
    show({
      ...role,
      grants: [
        {
          scope: "mcp:read",
          selectors: [
            { resourceKind: "mcp", resourceId: "*", projectId: "project-a" },
          ],
        },
      ],
    });
    const view = screen.getByRole("button", { name: "View GitHub" });
    expect(view.getAttribute("aria-pressed")).toBe("true");
    expect(view.getAttribute("aria-disabled")).toBe("false");
    const use = screen.getByRole("button", { name: "Connect GitHub" });
    expect(use.getAttribute("aria-pressed")).toBe("false");
    expect(use.getAttribute("aria-disabled")).toBe("false");
    expect(
      screen
        .getByRole("button", { name: "View Default" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
  });

  it("does not offer to untick View that Manage above would still give", () => {
    show({
      ...role,
      grants: (["mcp:read", "mcp:write"] as const).map((scope) => ({
        scope,
        selectors: [
          { resourceKind: "mcp", resourceId: "*", projectId: "project-a" },
        ],
      })),
    });
    const view = screen.getByRole("button", { name: "View GitHub" });
    expect(view.getAttribute("aria-disabled")).toBe("true");
    expect(
      screen
        .getByRole("button", { name: "Manage GitHub" })
        .getAttribute("aria-disabled"),
    ).toBe("false");
  });

  it("unticks a level one server gets from a wider grant by splitting it", () => {
    show({
      ...role,
      grants: [{ scope: "mcp:connect" }],
    });
    fireEvent.click(screen.getByRole("button", { name: "Connect GitHub" }));
    expect(
      screen
        .getByRole("button", { name: "Connect GitHub" })
        .getAttribute("aria-pressed"),
    ).toBe("false");
    expect(
      screen
        .getByRole("button", { name: "Connect Linear" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
    const form = savedForm();
    expect(form.removeGrants).toEqual([{ scope: "mcp:connect" }]);
    expect(form.addGrants).toEqual([
      {
        scope: "mcp:connect",
        selectors: [{ resourceKind: "mcp", resourceId: "server-b" }],
      },
    ]);
  });
});

it("grants a permission on ticked projects, in place", () => {
  renderEditor();
  openPlatformTab("Projects");
  expect(accessMenu("Run inference").textContent).toBe("No access");
  chooseAccess("Run inference", "Default");
  expect(accessMenu("Run inference").textContent).toBe("Default");
  // Unticking the last project takes the permission away.
  fireEvent.click(screen.getByRole("checkbox", { name: "Default" }));
  expect(accessMenu("Run inference").textContent).toBe("No access");
});

describe("a role read again while the editor is open", () => {
  type Grant = Role["grants"][number];
  const personalAuth: Grant = {
    scope: "mcp:auth",
    selectors: [
      {
        resourceKind: "mcp_auth_client",
        resourceId: "*",
        clientType: "remote_session",
        connectionOwner: "$represented_user",
      },
    ],
  };
  const blockedAuth: Grant = {
    scope: "mcp:blocked_auth",
    selectors: [
      {
        resourceKind: "mcp_auth_client",
        resourceId: "*",
        clientType: "service_account",
      },
    ],
  };
  const linear: Grant["selectors"] = [
    { resourceKind: "mcp", resourceId: "server-b" },
  ];

  function credential(label: string) {
    openSection("Credentials");
    return screen.getByRole("button", {
      name: (name) =>
        name === `Use ${label}` || name === `Use ${label}, blocked`,
    });
  }
  function toggleCredential(label: string) {
    fireEvent.click(credential(label));
  }
  function chosen(label: string): "Can use" | "Blocked" | "Not set" {
    const cell = credential(label);
    if (cell.getAttribute("aria-label")?.endsWith(", blocked"))
      return "Blocked";
    return cell.getAttribute("aria-pressed") === "true" ? "Can use" : "Not set";
  }
  function rename() {
    fireEvent.change(screen.getByDisplayValue("Test role"), {
      target: { value: "Renamed role" },
    });
  }
  function savedForm() {
    submit("Save role");
    expect(mocks.update).toHaveBeenCalledOnce();
    return mocks.update.mock.calls[0]![0].request.updateRoleForm;
  }

  it("does not revoke a credential rule the role gained while the editor was open", () => {
    const { reread } = renderEditor(role);
    reread({ ...role, grants: [personalAuth] });

    rename();
    const form = savedForm();
    expect(form.name).toBe("Renamed role");
    expect(form.removeGrants ?? []).toEqual([]);
    expect(form.addGrants ?? []).toEqual([]);
  });

  it("shows a credential rule the role gained while the editor was open", () => {
    const { reread } = renderEditor(role);
    reread({ ...role, grants: [personalAuth] });

    expect(chosen("Each person's own account")).toBe("Can use");
  });

  it("keeps a credential rule the editor started with", () => {
    renderEditor({ ...role, grants: [personalAuth] });
    rename();
    const form = savedForm();
    expect(form.removeGrants ?? []).toEqual([]);
    expect(form.addGrants ?? []).toEqual([]);
  });

  it("does not undo a block the role gained while the editor was open", () => {
    const { reread } = renderEditor({ ...role, grants: [personalAuth] });
    reread({ ...role, grants: [personalAuth, blockedAuth] });

    rename();
    const form = savedForm();
    expect(form.removeGrants ?? []).toEqual([]);
    expect(form.addGrants ?? []).toEqual([]);
  });

  it("shows a block the role gained while the editor was open", () => {
    const { reread } = renderEditor({ ...role, grants: [personalAuth] });
    reread({ ...role, grants: [personalAuth, blockedAuth] });

    expect(chosen("Service account")).toBe("Blocked");
  });

  it("does not revoke a permission the role gained while the editor was open", () => {
    const { reread } = renderEditor(role);
    reread({ ...role, grants: [{ scope: "mcp:connect", selectors: linear }] });

    rename();
    const form = savedForm();
    expect(form.removeGrants ?? []).toEqual([]);
    expect(form.addGrants ?? []).toEqual([]);
  });

  it("shows a permission the role gained while the editor was open", () => {
    const { reread } = renderEditor(role);
    reread({ ...role, grants: [{ scope: "mcp:connect", selectors: linear }] });
    openProject("Default");

    expect(
      screen
        .getByRole("button", { name: "Connect Linear" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
  });

  it("keeps the credential the person chose and the rule the role gained", () => {
    const { reread } = renderEditor(role);
    toggleCredential("Each person's own account");
    reread({ ...role, grants: [blockedAuth] });
    expect(chosen("Each person's own account")).toBe("Can use");
    expect(chosen("Service account")).toBe("Blocked");

    const form = savedForm();
    expect(form.addGrants).toEqual([personalAuth]);
    expect(form.removeGrants ?? []).toEqual([]);
  });

  it("narrows a grant on every credential to all but the one unticked", () => {
    const allAuth: Grant = {
      scope: "mcp:auth",
      selectors: [{ resourceKind: "mcp_auth_client", resourceId: "*" }],
    };
    mocks.authClients = [
      {
        id: "sa-1",
        name: "Reporting bot",
        clientType: "service_account",
        enabled: true,
        servers: [{ id: "server-a", projectId: "project-a", name: "GitHub" }],
      },
    ];
    try {
      renderEditor({ ...role, grants: [allAuth] });
      openSection("Credentials");
      fireEvent.click(screen.getByRole("button", { name: /^Service account/ }));
      expect(chosen("Reporting bot")).toBe("Can use");
      toggleCredential("Reporting bot");

      const form = savedForm();
      expect(form.removeGrants).toEqual([allAuth]);
      const added = (form.addGrants ?? []).flatMap(
        (grant: Grant) => grant.selectors ?? [],
      );
      expect(added.map((s: { clientType?: string }) => s.clientType)).toEqual([
        "remote_session",
        "static_credential",
        "pass_through",
        "ema",
        "slack_app",
      ]);
    } finally {
      mocks.authClients = [];
    }
  });

  it("takes away the stored rule the person switched off", () => {
    renderEditor({ ...role, grants: [personalAuth] });
    toggleCredential("Each person's own account");
    const form = savedForm();
    expect(form.removeGrants).toEqual([personalAuth]);
    expect(form.addGrants ?? []).toEqual([]);
  });

  it("takes away the permission the person switched off, not the one the role gained", () => {
    const github: Grant["selectors"] = [
      { resourceKind: "mcp", resourceId: "server-a" },
    ];
    const { reread } = renderEditor({
      ...role,
      grants: [{ scope: "mcp:connect", selectors: github }],
    });
    openProject("Default");
    fireEvent.click(screen.getByRole("button", { name: "Connect GitHub" }));
    reread({
      ...role,
      grants: [
        { scope: "mcp:connect", selectors: github },
        { scope: "mcp:read", selectors: linear },
      ],
    });

    const form = savedForm();
    expect(form.removeGrants).toEqual([
      { scope: "mcp:connect", selectors: github },
    ]);
    expect(form.addGrants ?? []).toEqual([]);
  });

  it("leaves the name being typed alone and offers nothing to save for the read itself", () => {
    const { reread } = renderEditor(role);
    rename();
    reread({ ...role, grants: [personalAuth] });

    expect(screen.getByDisplayValue("Renamed role")).toBeTruthy();
    fireEvent.change(screen.getByDisplayValue("Renamed role"), {
      target: { value: "Test role" },
    });
    expect(
      screen
        .getByRole("button", { name: "Save role" })
        .getAttribute("disabled"),
    ).not.toBeNull();
  });
});

describe("connection activity", () => {
  const sentences = {
    "mcp:write":
      "A person holding it also sees everyone's MCP connection attempts on those servers, and all of the project's connection activity, suspected problems included, when it is set on the whole project with no server left out.",
    "log:read": "Also shows everyone's MCP connection activity in the project.",
  };

  it("says Manage MCP servers shows everyone's connection activity", () => {
    renderEditor(role);
    openSection("MCP Access");
    expect(
      screen.getByLabelText(/^Manage: /).getAttribute("aria-label"),
    ).toContain(sentences["mcp:write"]);
  });

  it("says View tool logs shows everyone's connection activity", () => {
    renderEditor(role);
    openPlatformTab("Activity");
    expect(
      screen
        .getByLabelText(/^About View tool logs: /)
        .getAttribute("aria-label"),
    ).toContain(sentences["log:read"]);
  });
});
