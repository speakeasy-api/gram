import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import IdentitiesIndex from "./IdentitiesIndex";
import { saveState } from "@/pages/platform-admin/rbac-override-state";

const mocks = vi.hoisted(() => ({
  orgSlug: "example",
  orgRead: true,
  projectId: "project_current",
  workloadWrite: true,
  agents: vi.fn(),
  coverage: vi.fn(),
  roster: vi.fn(),
  session: {
    user: { id: "user_example" },
    organizationOverride: false,
    impersonatorEmail: undefined as string | undefined,
  },
}));
vi.mock("@/contexts/Auth", () => ({
  useIsPlatformAdmin: () => true,
  useOrganization: () => ({ id: "org_example", slug: mocks.orgSlug }),
  useSession: () => mocks.session,
  useProject: () => ({ id: mocks.projectId }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({}),
  useProjectSlugForRequests: () => "example",
  useSlugs: () => ({ orgSlug: "example", projectSlug: "example" }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string) =>
      scope === "workload:write" ? mocks.workloadWrite : mocks.orgRead,
  }),
}));
vi.mock("@gram/client/react-query/_context.js", () => ({
  useGramContext: () => ({}),
}));
vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({ data: { members: [] } }),
}));
vi.mock("@gram/client/react-query/roles.js", () => ({
  useRoles: () => ({ data: { roles: [] } }),
}));
vi.mock("./identityRoster", async (original) => ({
  ...(await original<typeof import("./identityRoster")>()),
  fetchRegisteredAgents: (...args: unknown[]) => mocks.agents(...args),
  fetchIdentityRoster: (...args: unknown[]) => mocks.roster(...args),
}));
vi.mock("./identityDeviceCoverage", async (original) => ({
  ...(await original<typeof import("./identityDeviceCoverage")>()),
  fetchDeviceCoverage: (...args: unknown[]) => mocks.coverage(...args),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => children,
}));
vi.mock("@/components/page-layout", () => {
  const Box = ({ children }: { children: ReactNode }) => <div>{children}</div>;
  return {
    Page: Object.assign(Box, {
      Header: Object.assign(Box, { Breadcrumbs: () => null }),
      Body: Box,
      Section: Object.assign(Box, {
        Title: Box,
        Description: Box,
        CTA: Box,
        Body: Box,
      }),
      Toolbar: Object.assign(Box, {
        Leading: Box,
        Actions: Box,
        Search: () => null,
        // Each filter holding a value gets a clear button, the way the real
        // sheet gives its chips one, so a test can take a filter back off.
        Filters: ({
          schema,
          values,
          onClear,
        }: {
          schema: { id: string }[];
          values: Record<string, unknown>;
          onClear: (id: string) => void;
        }) => (
          <div data-testid="filters">
            {schema.map((item) => item.id).join(",")}
            {Object.entries(values)
              .filter(([, value]) =>
                Array.isArray(value) ? value.length > 0 : value != null,
              )
              .map(([id]) => (
                <button key={id} type="button" onClick={() => onClear(id)}>
                  Clear {id}
                </button>
              ))}
          </div>
        ),
      }),
    }),
  };
});
vi.mock("@/components/chart/stat-tile", () => ({
  StatTile: () => null,
  StatTileSkeleton: () => null,
  StatTileGroup: ({ children }: { children: ReactNode }) => children,
}));
vi.mock("@/components/ui/Table", () => ({
  Table: ({ data }: { data: { id: string; name: string }[] }) => (
    <div data-testid="rows">
      {data.map((row) => (
        <div key={row.id}>{row.name}</div>
      ))}
    </div>
  ),
}));

afterEach(cleanup);
beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  mocks.orgSlug = "example";
  mocks.orgRead = true;
  mocks.projectId = "project_current";
  mocks.workloadWrite = true;
  mocks.session = {
    user: { id: "user_example" },
    organizationOverride: false,
    impersonatorEmail: undefined,
  };
  mocks.agents.mockResolvedValue({
    items: [{ id: "agent_example", name: "Registered agent" }],
  });
  mocks.coverage.mockResolvedValue({
    byUserId: new Map(),
    byEmail: new Map(),
    deviceCount: 0,
    truncated: false,
  });
  mocks.roster.mockResolvedValue([
    {
      userId: "unknown_subject",
      userType: "external",
      totalInputTokens: 0,
      totalOutputTokens: 0,
      lastSeenUnixNano: "0",
    },
    {
      userId: "human@example.com",
      userType: "external",
      totalInputTokens: 0,
      totalOutputTokens: 0,
      lastSeenUnixNano: "0",
    },
  ]);
});
/** Every rendered table's text, so an assertion does not care which one. */
const rowsText = () =>
  screen
    .getAllByTestId("rows")
    .map((node) => node.textContent)
    .join(" ");

function setup(search = "", kind: "person" | "agent" = "agent") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const tree = () => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[`/identities${search}`]}>
        <IdentitiesIndex kind={kind} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const result = render(tree());
  return { ...result, rerenderPage: () => result.rerender(tree()) };
}
it("skips organization-only device coverage for a project reader", async () => {
  mocks.orgRead = false;
  setup();
  await screen.findByText("Registered agent");
  expect(mocks.coverage).not.toHaveBeenCalled();
});
it("lists agents in the read-only demo without offering registration", async () => {
  mocks.orgSlug = "acme-demo";
  setup();
  await screen.findByText("Registered agent");
  expect(screen.queryByRole("link", { name: /New agent identity/ })).toBeNull();
  expect(screen.queryByRole("link", { name: /Set up Claude Tag/ })).toBeNull();
});

it("excludes anonymous identities until they are asked for", async () => {
  // The roster is mostly opaque client ids from personal-credential
  // sessions. Opening the page full of them reads as broken rather than as
  // complete, so the filter is on before anyone touches it.
  setup("", "person");
  await screen.findByText("human@example.com");
  expect(rowsText()).not.toContain("unknown_subject");
  // The chip's own wording is the schema's `allLabel`; the stub here renders
  // dimension ids, so this asserts the dimension is offered at all.
  expect(screen.getByTestId("filters").textContent).toContain("anonymous");
});

it("includes anonymous identities when the filter asks for them", async () => {
  // The opt-in path, not just the default exclusion: a link written to show
  // exactly these rows has to land on them.
  setup("?anonymous=included", "person");
  await waitFor(() => expect(rowsText()).toContain("unknown_subject"));
  expect(rowsText()).toContain("human@example.com");
});

it.each(["unknown", "unknown,agent"])(
  "preserves legacy kind=%s and exposes a clearable filter",
  async (kind) => {
    setup(`?kind=${kind}`, "person");
    await waitFor(() => expect(rowsText()).toContain("unknown_subject"));
    expect(
      screen
        .getAllByTestId("rows")
        .map((node) => node.textContent)
        .join(" "),
    ).not.toContain("human@example.com");
    // The kind filter is still honoured and still clearable, now through the
    // filter list rather than a segmented control the two tables made
    // redundant. Clearing it puts the rows it was hiding back.
    expect(screen.getByTestId("filters").textContent).toContain("kind");
    await userEvent.click(screen.getByRole("button", { name: "Clear kind" }));
    await waitFor(() => expect(rowsText()).toContain("human@example.com"));
  },
);

it("reads a separate agents roster when the current project changes", async () => {
  const { rerenderPage } = setup();
  await screen.findByText("Registered agent");
  expect(mocks.agents).toHaveBeenCalledWith(
    expect.anything(),
    expect.objectContaining({ projectId: "project_current" }),
    expect.anything(),
  );

  mocks.projectId = "project_other";
  mocks.agents.mockResolvedValue({
    items: [{ id: "agent_other", name: "Other project agent" }],
  });
  rerenderPage();

  expect(screen.queryByText("Registered agent")).toBeNull();
  await screen.findByText("Other project agent");
  expect(mocks.agents).toHaveBeenLastCalledWith(
    expect.anything(),
    expect.objectContaining({ projectId: "project_other" }),
    expect.anything(),
  );
});

it("keeps agents visible and refetches their permissions when the RBAC override changes", async () => {
  setup("", "agent");
  await screen.findByText("Registered agent");
  expect(mocks.agents).toHaveBeenCalledTimes(1);
  act(() => {
    saveState({
      enabled: true,
      scopes: { "agent:read": { enabled: false, resources: null } },
    });
    window.dispatchEvent(new Event("rbac-override-change"));
  });
  await waitFor(() => expect(mocks.agents).toHaveBeenCalledTimes(2));
  expect(await screen.findByText("Registered agent")).toBeTruthy();
  expect(screen.getByText("New agent identity")).toBeTruthy();
});

it("offers the Claude Tag setup only to someone who can trust a platform", async () => {
  mocks.agents.mockResolvedValue({ items: [] });
  setup("", "agent");
  expect(await screen.findByText("Set up Claude Tag")).toBeTruthy();
  cleanup();
  // Claude Tag signs in with workload identity: without workload:write the
  // wizard would refuse the setup at its Agent sign-in step.
  mocks.workloadWrite = false;
  setup("", "agent");
  expect(await screen.findByText("New agent identity")).toBeTruthy();
  expect(screen.queryByText("Set up Claude Tag")).toBeNull();
});

it("does not read the people roster on the agents roster", async () => {
  mocks.agents.mockResolvedValue({ items: [] });
  setup("", "agent");
  await waitFor(() => expect(mocks.agents).toHaveBeenCalled());
  expect(mocks.roster).not.toHaveBeenCalled();
  expect(mocks.coverage).not.toHaveBeenCalled();
});

// Ported from the agent-management page's tests when that page was retired.
// A support session is reading on someone else's behalf, and an agent's
// management API answers to the owner — so the roster does not read it at all
// rather than reading it as the person being supported.
it("does not read agents in an organization override session", async () => {
  mocks.session = {
    user: { id: "user_example" },
    organizationOverride: true,
    impersonatorEmail: undefined,
  };
  setup("", "agent");
  await screen.findByTestId("filters");
  expect(mocks.agents).not.toHaveBeenCalled();
  expect(screen.queryByText("New agent identity")).toBeNull();
});

it("does not read agents while impersonating", async () => {
  mocks.session = {
    user: { id: "user_example" },
    organizationOverride: false,
    impersonatorEmail: "support@example.test",
  };
  setup("", "agent");
  await screen.findByTestId("filters");
  expect(mocks.agents).not.toHaveBeenCalled();
  expect(screen.queryByText("New agent identity")).toBeNull();
});
