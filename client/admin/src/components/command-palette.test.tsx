import type { AdminListPluginRepositoryMigrationsRequest } from "@gram/admin-client/models/operations/adminlistpluginrepositorymigrations";
import { queryOptions } from "@tanstack/react-query";
import { detectPlatform } from "@tanstack/react-hotkeys";
import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type {
  AdminOrganization,
  ListOrganizationsParams,
} from "@/lib/gramAdminApi";
import { organizationDashboardUrl } from "@/lib/gramAdminApi";
import { routeTree } from "@/routeTree.gen";
import { anOrganization } from "@/test/fixtures";
import { renderRouteTree } from "@/test/harness";

type Mounted = Awaited<ReturnType<typeof renderRouteTree>>;

const mocks = vi.hoisted(() => ({
  listCustomDomains: vi.fn(),
  listAIProducts: vi.fn(),
  listPluginRepositoryMigrations: vi.fn(),
  getSession: vi.fn(),
  listUsers: vi
    .fn()
    .mockResolvedValue({ users: [], total: 0, page: 1, limit: 50 }),
  listOrganizations: vi.fn(),
  getOrganization: vi.fn(),
  getOrganizationStats: vi.fn(),
  listOrganizationProjects: vi.fn(),
  listOrganizationMembers: vi.fn(),
}));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return {
    ...actual,
    getSession: mocks.getSession,
    listUsers: mocks.listUsers,
    listOrganizations: mocks.listOrganizations,
    getOrganization: mocks.getOrganization,
    getOrganizationStats: mocks.getOrganizationStats,
    listOrganizationProjects: mocks.listOrganizationProjects,
    listOrganizationMembers: mocks.listOrganizationMembers,
  };
});

vi.mock("@/pages/organization/Onboarding", () => ({
  OnboardingRoute: () => <h1>Tenant onboarding</h1>,
}));

vi.mock("@gram/admin-client/funcs/adminListPluginRepositoryMigrations", () => ({
  adminListPluginRepositoryMigrations: async (
    _client: unknown,
    request: AdminListPluginRepositoryMigrationsRequest,
    { signal }: { signal: AbortSignal },
  ) => ({
    ok: true,
    value: await mocks.listPluginRepositoryMigrations(request, signal),
  }),
}));

vi.mock("@/lib/adminQueries", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/adminQueries")>();
  return {
    ...actual,
    adminListCustomDomainsQuery: (request = {}) =>
      queryOptions({
        queryKey: ["customDomains", request],
        queryFn: () => mocks.listCustomDomains(request),
      }),
    aiProductsListQuery: (request = {}) =>
      queryOptions({
        queryKey: ["aiProducts", request],
        queryFn: () => mocks.listAIProducts(request),
      }),
  };
});

const ORG = anOrganization({
  id: "org_01JQ",
  name: "Northwind Logistics",
  slug: "northwind",
});

// Named so no term that finds one finds the other: the search assertions below
// are about which record the server was asked for, and two records sharing a
// word cannot tell a passing filter from a passing request.
const OTHER = anOrganization({
  id: "org_01ZZ",
  name: "Umbrella Freight",
  slug: "umbrella",
  account_type: "enterprise",
  disabled_at: "2026-02-01T00:00:00Z",
});

// A second active record. Two handoffs at once cannot be ORG and OTHER: a
// search matches OTHER perfectly well, but it is disabled and is deliberately
// offered no handoff row. The term the two-handoff test types matches all three
// records, so what it demonstrates is three results carrying two handoffs.
const THIRD = anOrganization({
  id: "org_01AA",
  name: "Redwood Analytics",
  slug: "redwood",
  account_type: "payg",
});

const RECORDS = [ORG, OTHER, THIRD];

// The one press that opens the palette, in the modifier this platform resolves
// `Mod` to. Read from the library rather than hardcoded, because the hotkey the
// component registers is resolved by the same function: a test naming Meta
// outright would pass on a developer's Mac and fail on CI.
const MOD = detectPlatform() === "mac" ? { metaKey: true } : { ctrlKey: true };

function pressTheShortcut(): void {
  fireEvent.keyDown(document, { key: "k", ...MOD });
}

function palette(): HTMLElement {
  return screen.getByRole("dialog");
}

// The record header's heading. The sidebar, the breadcrumb, and the details
// row repeat the organization's name, so a text query matches several elements
// at once and only passes during a render where exactly one of them is up.
// The heading is the one copy, and it shows once the organization query the
// palette shares with the record layout has resolved.
function recordHeading(): Promise<HTMLElement> {
  return screen.findByRole("heading", { name: ORG.name });
}

// Record rows are matched anchored throughout. Each one is followed by its own
// "Open in Dashboard for <record>" row, so an unanchored name matches both and
// every query for a record becomes ambiguous.

function type(term: string): void {
  fireEvent.change(within(palette()).getByRole("combobox"), {
    target: { value: term },
  });
}

// Fake only the search interval, never route loading or Testing Library's
// async polling. Restore the clock even when an immediate assertion fails.
function withSearchClock(run: () => void): void {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  try {
    run();
  } finally {
    vi.useRealTimers();
  }
}

function advanceSearchClock(ms: number): void {
  act(() => {
    vi.advanceTimersByTime(ms);
  });
}

function typeAndDebounce(term: string): void {
  withSearchClock(() => {
    type(term);
    advanceSearchClock(200);
  });
}

// Every term the palette asked the server about, in order. The table on the
// page behind it shares this mock and sends no term, so carrying one is what
// tells the palette's requests apart from its.
function searchedFor(): string[] {
  return mocks.listOrganizations.mock.calls
    .map((call) => call[0] as ListOrganizationsParams)
    .flatMap((params) => (params.q ? [params.q] : []));
}

// The forms the palette built, in the order it submitted them. A real submit
// would try to navigate the test document, and happy-dom has no tab to open, so
// the call is captured instead of performed and the element read afterwards.
let submitted: HTMLFormElement[] = [];
// Whether each form was still in the document at the moment it was submitted.
// A submit from a detached form does nothing at all, and Firefox abandons the
// navigation when the form leaves before the submission task runs.
let connectedAtSubmit: boolean[] = [];
let router: Mounted["router"] | undefined;

async function renderWithSubmitCaptured(): Promise<void> {
  ({ router } = await renderRouteTree(routeTree, {
    initialPath: "/organizations",
  }));
}

beforeEach(() => {
  mocks.listCustomDomains.mockReset();
  mocks.listCustomDomains.mockResolvedValue({ customDomains: [] });
  mocks.listAIProducts.mockReset();
  mocks.listAIProducts.mockResolvedValue({ products: [], truncated: false });
  mocks.listPluginRepositoryMigrations.mockReset();
  mocks.listPluginRepositoryMigrations.mockResolvedValue({ items: [] });
  submitted = [];
  connectedAtSubmit = [];
  router = undefined;
  vi.spyOn(HTMLFormElement.prototype, "submit").mockImplementation(function (
    this: HTMLFormElement,
  ) {
    // The helper detaches the form immediately after this returns, so the
    // element is held rather than its attributes read later off the document.
    submitted.push(this);
    connectedAtSubmit.push(this.isConnected);
  });
  mocks.getSession.mockReset();
  mocks.getSession.mockResolvedValue({
    email: "ops@example.test",
    name: "Ops",
  });
  mocks.listOrganizations.mockReset();
  // Answers the palette the way the server does, so a test can tell a record
  // the request found from one a client-side filter let through.
  mocks.listOrganizations.mockImplementation(
    (params: ListOrganizationsParams) => {
      const term = params.q?.toLowerCase() ?? "";
      if (!term) return Promise.resolve({ organizations: RECORDS });
      return Promise.resolve({
        organizations: RECORDS.filter(
          (org) =>
            org.name.toLowerCase().includes(term) ||
            org.slug.toLowerCase().includes(term) ||
            org.id.toLowerCase() === term,
        ),
      });
    },
  );
  mocks.getOrganization.mockReset();
  mocks.getOrganization.mockImplementation((idOrSlug: string) => {
    const found = RECORDS.find(
      (org) => org.id === idOrSlug || org.slug === idOrSlug,
    );
    return found
      ? Promise.resolve(found)
      : Promise.reject(new Error(`no organization ${idOrSlug}`));
  });
  mocks.getOrganizationStats.mockReset();
  mocks.getOrganizationStats.mockResolvedValue({
    total: 2,
    created_last_7_days: 0,
    customers: 1,
    customers_created_last_7_days: 0,
    trials_ending_soon: 0,
    disabled: 1,
    disabled_last_7_days: 0,
  });
  mocks.listOrganizationProjects.mockReset();
  mocks.listOrganizationProjects.mockResolvedValue({ projects: [] });
  mocks.listOrganizationMembers.mockReset();
  mocks.listOrganizationMembers.mockResolvedValue({ members: [] });
  vi.stubGlobal(
    "fetch",
    vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ logs: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    ),
  );
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("CommandPalette", () => {
  it("offers the MCP Registry page for staff promotion reviews", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });
    pressTheShortcut();
    await screen.findByRole("dialog");
    type("MCP Registry");
    expect(
      await within(palette()).findByRole("option", { name: /MCP Registry/ }),
    ).toBeTruthy();
  });

  it("opens on the shortcut and closes on the same press", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });
    expect(screen.queryByRole("dialog")).toBeNull();

    pressTheShortcut();
    expect(await screen.findByRole("dialog")).toBeTruthy();

    // The press an operator reaches for to dismiss it is the one that opened
    // it, so the shortcut has to answer both.
    pressTheShortcut();
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).toBeNull();
    });
  });

  it("opens from the button in the header", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    fireEvent.click(
      screen.getByRole("button", {
        name: "Search organizations, custom domains, AI clients, plugin repositories, and pages",
      }),
    );

    expect(await screen.findByRole("dialog")).toBeTruthy();
  });

  it("opens the organization that was chosen", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/organizations",
    });

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("northwind");

    const result = await within(palette()).findByRole("option", {
      name: /^Northwind Logistics/,
    });
    fireEvent.click(result);

    await waitFor(() => {
      expect(router.state.location.pathname).toBe(`/organizations/${ORG.slug}`);
    });
  });

  it("keeps a record the server matched on something other than its name", async () => {
    // The whole reason cmdk's own filter is switched off. An id matches the
    // record exactly on the server and appears nowhere in its name, so a
    // client-side filter would hide the one row a pasted id asked for.
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce(ORG.id);

    expect(
      await within(palette()).findByRole("option", {
        name: /^Northwind Logistics/,
      }),
    ).toBeTruthy();
  });

  it("searches disabled organizations as well as active ones", async () => {
    // The table defaults to active only. The palette is how an operator reaches
    // a record they already have in mind, and a disabled one is a leading
    // reason to go looking.
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("umbrella");

    expect(
      await within(palette()).findByRole("option", {
        name: /^Umbrella Freight/,
      }),
    ).toBeTruthy();

    expect(mocks.listOrganizations).toHaveBeenCalledWith(
      expect.objectContaining({
        q: "umbrella",
        disabled_status: "all",
      }),
    );
  });

  it("asks for paying organizations ahead of free ones", async () => {
    // The palette shows a handful of rows, so the order is decided where the
    // cut is made: on the server, before the limit applies.
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("umbrella");

    await within(palette()).findByRole("option", {
      name: /^Umbrella Freight/,
    });

    expect(mocks.listOrganizations).toHaveBeenCalledWith(
      expect.objectContaining({ q: "umbrella", sort: "account_tier" }),
    );
  });

  it("says a disabled record is disabled", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("umbrella");

    // "Disabled" is part of the option's name, beside the slug. Reading
    // textContent would also pass on a copy of the word outside that option.
    await within(palette()).findByRole("option", {
      name: /^Umbrella Freight\b.*\bDisabled\b/,
    });
  });

  it("asks for one term per burst of typing", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");

    withSearchClock(() => {
      type("n");
      advanceSearchClock(50);
      type("no");
      advanceSearchClock(50);
      type("nor");
      advanceSearchClock(50);
      type("northwind");
      advanceSearchClock(199);
      expect(searchedFor()).toEqual([]);
      advanceSearchClock(1);
      expect(searchedFor()).toEqual(["northwind"]);
    });

    await within(palette()).findByRole("option", {
      name: /^Northwind Logistics/,
    });

    // The keystrokes in between reached no request: each one supersedes the
    // debounce the one before it set.
    expect(searchedFor()).toEqual(["northwind"]);
  });

  it("offers each matched organization a direct dashboard handoff", async () => {
    await renderWithSubmitCaptured();

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("northwind");
    await within(palette()).findByRole("option", {
      name: /^Northwind Logistics/,
    });

    const handoff = within(palette()).getByRole("option", {
      name: /Open in Dashboard for Northwind Logistics/,
    });
    fireEvent.click(handoff);

    // The same request RecordHeader's button makes: a POST, so the admin origin
    // check protects handoff issuance, opened in a tab of its own.
    expect(submitted).toHaveLength(1);
    expect(submitted[0]?.method.toLowerCase()).toBe("post");
    expect(submitted[0]?.getAttribute("action")).toBe(
      organizationDashboardUrl(ORG.id),
    );
    expect(submitted[0]?.target).toBe("_blank");
    // noreferrer would make Chromium send `Origin: null` for this POST, which
    // the admin CSRF middleware correctly rejects.
    expect(submitted[0]?.getAttribute("rel")).toBe("noopener");
  });

  it("submits the handoff from a form that is still in the document", async () => {
    await renderWithSubmitCaptured();

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("northwind");
    const handoff = await within(palette()).findByRole("option", {
      name: /Open in Dashboard for Northwind Logistics/,
    });
    fireEvent.click(handoff);

    // Connected when it ran, and still connected afterwards. The second half is
    // the regression guard: detaching the form synchronously after `submit()`
    // leaves this passing in Chromium and silently opens nothing in Firefox,
    // because the submission is processed in a later task.
    expect(connectedAtSubmit).toEqual([true]);
    expect(submitted[0]?.isConnected).toBe(true);
  });

  it("offers no dashboard handoff for a disabled organization", async () => {
    // The endpoint refuses a disabled record outright, so the row would open a
    // new tab onto a 404 — somewhere nothing on this page could explain it.
    await renderWithSubmitCaptured();

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("umbrella");

    await within(palette()).findByRole("option", { name: /^Umbrella Freight/ });
    expect(
      within(palette()).queryByRole("option", {
        name: /Open in Dashboard for Umbrella Freight/,
      }),
    ).toBeNull();
  });

  it("names the record each handoff belongs to", async () => {
    // Every one of these rows reads "Open in Dashboard", so without the record
    // in the accessible name a screen reader hears a run of identical options.
    await renderWithSubmitCaptured();

    pressTheShortcut();
    await screen.findByRole("dialog");
    // A letter all three records carry. Two of them are active and get a
    // handoff row; the disabled one is listed without one.
    typeAndDebounce("r");

    await within(palette()).findByRole("option", {
      name: /Open in Dashboard for Northwind Logistics/,
    });
    expect(
      within(palette()).getByRole("option", {
        name: /Open in Dashboard for Redwood Analytics/,
      }),
    ).toBeTruthy();

    // Three records matched and two handoffs are drawn, which is the whole of
    // what the fixtures above are arranged to show: the disabled record is
    // listed like the others and offered no handoff of its own.
    expect(
      within(palette()).getAllByRole("option", {
        name: /^Redwood Analytics|^Northwind Logistics|^Umbrella Freight/,
      }),
    ).toHaveLength(3);
    expect(
      within(palette()).getAllByRole("option", {
        name: /Open in Dashboard for/,
      }),
    ).toHaveLength(2);
  });

  it("leaves the admin record open behind the handoff", async () => {
    await renderWithSubmitCaptured();

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("northwind");
    const handoff = await within(palette()).findByRole("option", {
      name: /Open in Dashboard for Northwind Logistics/,
    });
    fireEvent.click(handoff);

    // The palette closes, but nothing navigated: the dashboard opens in a tab
    // of its own and the operator keeps the admin page they were on.
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).toBeNull();
    });
    expect(router?.state.location.pathname).toBe("/organizations");
  });

  it("says so when a term matches no organization", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("nothing-by-this-name");

    // Its own words, not the one the group shows while a request is open: an
    // operator told "Searching..." forever reads a finished search as a hung
    // one, and one told "No organizations match" mid-flight reads the opposite.
    expect(
      await within(palette()).findByText("No organizations match."),
    ).toBeTruthy();
  });

  it("does not call a term empty while its first request is still open", async () => {
    // The first search of a session has no previous term for keepPreviousData
    // to hold, so `data` is undefined mid-flight with nothing marking it as
    // placeholder. Reading that as "no rows" reports a record that does exist
    // as missing, in the window before its own request answers.
    let release:
      | ((value: { organizations: AdminOrganization[] }) => void)
      | undefined;
    mocks.listOrganizations.mockImplementation(
      (params: ListOrganizationsParams) => {
        if (!params.q) return Promise.resolve({ organizations: RECORDS });
        return new Promise((resolve) => {
          release = resolve;
        });
      },
    );

    await renderRouteTree(routeTree, { initialPath: "/organizations" });
    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("northwind");

    // Wait for the request to actually be in flight rather than for the
    // debounce: before it is issued the group is legitimately "Searching...",
    // so asserting earlier would pass with or without the fix.
    await waitFor(() => {
      expect(mocks.listOrganizations).toHaveBeenCalledWith(
        expect.objectContaining({ q: "northwind" }),
      );
    });

    expect(within(palette()).queryByText("No organizations match.")).toBeNull();
    expect(within(palette()).getByText("Searching...")).toBeTruthy();

    release?.({ organizations: [ORG] });
    expect(
      await within(palette()).findByRole("option", {
        name: /^Northwind Logistics/,
      }),
    ).toBeTruthy();
  });

  it("does not show one term's records under another term's box", async () => {
    // `keepPreviousData` holds the previous term's rows while the next request
    // is open, and Enter lands on whatever is highlighted.
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("northwind");
    await within(palette()).findByRole("option", {
      name: /^Northwind Logistics/,
    });

    withSearchClock(() => {
      type("umbrella");

      // Gone in the same commit the term changed in, rather than when the request
      // for the new one lands.
      expect(
        within(palette()).queryByRole("option", {
          name: /^Northwind Logistics/,
        }),
      ).toBeNull();
      advanceSearchClock(200);
    });

    expect(
      await within(palette()).findByRole("option", {
        name: /^Umbrella Freight/,
      }),
    ).toBeTruthy();
  });

  it.each(["Projects", "Users"])("goes to the %s page", async (destination) => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/organizations",
    });

    pressTheShortcut();
    await screen.findByRole("dialog");

    fireEvent.click(
      within(palette()).getByRole("option", { name: destination }),
    );

    await waitFor(() => {
      expect(router.state.location.pathname).toBe(
        `/${destination.toLowerCase()}`,
      );
    });
  });

  it("offers the AI client review queue page and opens it", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/organizations",
    });
    pressTheShortcut();
    await screen.findByRole("dialog");
    type("uncovered");

    fireEvent.click(
      await within(palette()).findByRole("option", {
        name: "AI client review queue",
      }),
    );
    await waitFor(() =>
      expect(router.state.location.pathname).toBe("/ai-clients/review"),
    );
  });

  it("finds a page by a word that is not in its name", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");
    type("tenants");

    expect(
      within(palette()).getByRole("option", { name: "Organizations" }),
    ).toBeTruthy();
  });

  it("offers the record's own views while the operator is inside one", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: `/organizations/${ORG.slug}`,
    });
    await recordHeading();

    pressTheShortcut();
    await screen.findByRole("dialog");

    fireEvent.click(
      await within(palette()).findByRole("option", { name: "Billing" }),
    );

    await waitFor(() => {
      expect(router.state.location.pathname).toBe(
        `/organizations/${ORG.slug}/billing`,
      );
    });
  });

  it.each([
    { idOrSlug: ORG.id, keyword: "steps" },
    { idOrSlug: ORG.slug, keyword: "template" },
  ])(
    "finds onboarding by $keyword and preserves $idOrSlug",
    async ({ idOrSlug, keyword }) => {
      const { router } = await renderRouteTree(routeTree, {
        initialPath: `/organizations/${idOrSlug}`,
      });
      await recordHeading();
      pressTheShortcut();
      await screen.findByRole("dialog");
      type(keyword);
      fireEvent.click(
        await within(palette()).findByRole("option", { name: "Onboarding" }),
      );
      await waitFor(() => {
        expect(router.state.location.pathname).toBe(
          `/organizations/${idOrSlug}/onboarding`,
        );
      });
      await screen.findByRole("heading", { name: "Tenant onboarding" });
    },
  );

  it("offers no record views off a record", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");

    expect(
      within(palette()).queryByRole("option", { name: "Billing" }),
    ).toBeNull();
    expect(
      within(palette()).queryByRole("option", { name: "Onboarding" }),
    ).toBeNull();
  });

  it("forgets the term when it closes", async () => {
    await renderRouteTree(routeTree, { initialPath: "/organizations" });

    pressTheShortcut();
    await screen.findByRole("dialog");
    typeAndDebounce("northwind");
    await within(palette()).findByRole("option", {
      name: /^Northwind Logistics/,
    });

    pressTheShortcut();
    await waitFor(() => {
      expect(screen.queryByRole("dialog")).toBeNull();
    });

    pressTheShortcut();
    const reopened = await screen.findByRole("dialog");
    // A term left behind would be sitting above records fetched for it before
    // the palette was last dismissed.
    expect(within(reopened).getByRole("combobox")).toHaveProperty("value", "");
    expect(
      within(reopened).queryByRole("option", { name: /^Northwind Logistics/ }),
    ).toBeNull();
  });
});

describe("custom domain search", () => {
  it("waits until the palette opens and a search is entered", async () => {
    await renderWithSubmitCaptured();
    expect(mocks.listCustomDomains).not.toHaveBeenCalled();
    pressTheShortcut();
    await screen.findByRole("dialog");
    // Open, but still idle: the inventory is fetched only once a term is in
    // the box. Asserting before the dialog is up passes either way.
    expect(mocks.listCustomDomains).not.toHaveBeenCalled();
    type("example.test");
    await waitFor(() => expect(mocks.listCustomDomains).toHaveBeenCalledOnce());
  });

  it("matches a domain beyond the display limit and opens its own organization", async () => {
    mocks.listCustomDomains.mockResolvedValue({
      customDomains: [
        ...Array.from({ length: 20 }, (_, i) => ({
          id: `other_${i}`,
          domain: `other${i}.example.test`,
          organizationId: OTHER.id,
          organizationName: OTHER.name,
          organizationSlug: OTHER.slug,
        })),
        {
          id: "domain_1",
          domain: "mcp.example.test",
          organizationId: ORG.id,
          organizationName: ORG.name,
          organizationSlug: ORG.slug,
        },
      ],
    });
    await renderWithSubmitCaptured();
    pressTheShortcut();
    type("MCP.EXAMPLE");
    fireEvent.click(
      await within(palette()).findByRole("option", {
        name: /mcp.example.test/,
      }),
    );
    await waitFor(() =>
      expect(router?.state.location.pathname).toBe(
        `/organizations/${ORG.slug}/custom-domain`,
      ),
    );
  });

  it("isolates a failed domain search from organization results", async () => {
    mocks.listCustomDomains.mockRejectedValue(new Error("unavailable"));
    await renderWithSubmitCaptured();
    pressTheShortcut();
    type(ORG.name);
    await within(palette()).findByText("Could not search custom domains.");
    expect(
      await within(palette()).findByRole("option", {
        name: new RegExp(`^${ORG.name}`),
      }),
    ).toBeTruthy();
  });
});

describe("AI client search", () => {
  it("waits until the palette opens and a search is entered", async () => {
    await renderWithSubmitCaptured();
    pressTheShortcut();
    await screen.findByRole("dialog");
    expect(mocks.listAIProducts).not.toHaveBeenCalled();
    type("example");
    await waitFor(() =>
      expect(mocks.listAIProducts).toHaveBeenCalledWith({
        includeDeleted: true,
      }),
    );
  });

  it("matches a product by id beyond the display limit and opens it", async () => {
    mocks.listAIProducts.mockResolvedValue({
      products: [
        ...Array.from({ length: 20 }, (_, i) => ({
          id: `other-tool-${i}`,
          displayName: `Other Tool ${i}`,
          vendorKey: "other",
          documentCount: 0,
          deleted: false,
          updatedAt: new Date("2026-02-01T00:00:00Z"),
        })),
        {
          id: "example-cli",
          displayName: "Example CLI",
          vendorKey: "example",
          documentCount: 1,
          deleted: true,
          updatedAt: new Date("2026-02-01T00:00:00Z"),
        },
      ],
      truncated: false,
    });
    await renderWithSubmitCaptured();
    pressTheShortcut();
    type("EXAMPLE-CLI");
    const option = await within(palette()).findByRole("option", {
      name: /Example CLI/,
    });
    expect(option.textContent).toContain("Deleted · example-cli");
    fireEvent.click(option);
    await waitFor(() =>
      expect(router?.state.location.pathname).toBe(
        "/ai-clients/products/example-cli",
      ),
    );
  });

  it("searches on the server when the product list is cut short", async () => {
    const product = (id: string, displayName: string) => ({
      id,
      displayName,
      vendorKey: "example",
      documentCount: 0,
      deleted: true,
      updatedAt: new Date("2026-02-01T00:00:00Z"),
    });
    mocks.listAIProducts.mockImplementation(
      async (request: { query?: string }) =>
        request.query === undefined
          ? { products: [product("other-tool", "Other Tool")], truncated: true }
          : { products: [product("late-cli", "Late CLI")], truncated: false },
    );
    await renderWithSubmitCaptured();
    pressTheShortcut();
    type("late-cli");
    const option = await within(palette()).findByRole("option", {
      name: /Late CLI/,
    });
    expect(mocks.listAIProducts).toHaveBeenCalledWith({
      query: "late-cli",
      includeDeleted: true,
    });
    fireEvent.click(option);
    await waitFor(() =>
      expect(router?.state.location.pathname).toBe(
        "/ai-clients/products/late-cli",
      ),
    );
  });

  it("hides the previous search's products while the next term settles", async () => {
    const product = (id: string, displayName: string) => ({
      id,
      displayName,
      vendorKey: "example",
      documentCount: 0,
      deleted: false,
      updatedAt: new Date("2026-02-01T00:00:00Z"),
    });
    mocks.listAIProducts.mockImplementation(
      async (request: { query?: string }) =>
        request.query === undefined
          ? { products: [], truncated: true }
          : request.query === "late-cli"
            ? { products: [product("late-cli", "Late CLI")], truncated: false }
            : {
                products: [
                  product("late", "Late"),
                  product("late-cli", "Late CLI"),
                ],
                truncated: false,
              },
    );
    await renderWithSubmitCaptured();
    pressTheShortcut();
    type("late-cli");
    await within(palette()).findByRole("option", { name: /Late CLI/ });
    type("late");
    expect(
      within(palette()).queryByRole("option", { name: /Late CLI/ }),
    ).toBeNull();
    within(palette()).getByText("Searching AI clients...");
    await within(palette()).findByRole("option", { name: /^Late\b(?! CLI)/ });
  });

  it("hides the previous search's error while the next term settles", async () => {
    mocks.listAIProducts.mockImplementation(
      async (request: { query?: string }) => {
        if (request.query === undefined) {
          return { products: [], truncated: true };
        }
        throw new Error("unavailable");
      },
    );
    await renderWithSubmitCaptured();
    pressTheShortcut();
    type("late-cli");
    await within(palette()).findByText("Could not search AI clients.");
    type("late");
    expect(
      within(palette()).queryByText("Could not search AI clients."),
    ).toBeNull();
    within(palette()).getByText("Searching AI clients...");
    await within(palette()).findByText("Could not search AI clients.");
  });

  it("isolates a failed product search from organization results", async () => {
    mocks.listAIProducts.mockRejectedValue(new Error("unavailable"));
    await renderWithSubmitCaptured();
    pressTheShortcut();
    type(ORG.name);
    await within(palette()).findByText("Could not search AI clients.");
    expect(
      await within(palette()).findByRole("option", {
        name: new RegExp(`^${ORG.name}`),
      }),
    ).toBeTruthy();
  });
});

describe("plugin repository migration search", () => {
  const first = "00000000-0000-4000-8000-000000000001";
  const second = "00000000-0000-4000-8000-000000000002";
  const repository = {
    projectId: second,
    organizationId: "org_fixture",
    projectName: "Invoice Automation",
    projectSlug: "p-invoices",
    repoOwner: "fixture",
    repoName: "legacy-connector",
    bound: false,
  };

  it("fetches one bounded search page and opens the matching project directly", async () => {
    mocks.listPluginRepositoryMigrations.mockImplementation(
      async ({
        search,
        projectId,
      }: AdminListPluginRepositoryMigrationsRequest) =>
        projectId === second
          ? { items: [repository] }
          : search
            ? { items: [repository], nextCursor: first }
            : { items: [] },
    );
    await renderWithSubmitCaptured();
    expect(mocks.listPluginRepositoryMigrations).not.toHaveBeenCalled();
    pressTheShortcut();
    await screen.findByRole("dialog");
    expect(mocks.listPluginRepositoryMigrations).not.toHaveBeenCalled();
    typeAndDebounce("a");
    typeAndDebounce("a".repeat(129));
    expect(mocks.listPluginRepositoryMigrations).not.toHaveBeenCalled();
    typeAndDebounce("LEGACY-CONNECTOR");
    await within(palette()).findByRole("option", {
      name: /fixture\/legacy-connector/,
    });
    expect(
      mocks.listPluginRepositoryMigrations.mock.calls.map(
        ([request]) => request,
      ),
    ).toEqual([{ search: "LEGACY-CONNECTOR" }]);
    expect(mocks.listOrganizationProjects).not.toHaveBeenCalled();
    for (const term of [second, "p-invoices"]) {
      typeAndDebounce(term);
      await within(palette()).findByRole("option", {
        name: /fixture\/legacy-connector.*Invoice Automation/,
      });
    }
    typeAndDebounce("INVOICE AUTOMATION");
    fireEvent.click(
      await within(palette()).findByRole("option", {
        name: /fixture\/legacy-connector/,
      }),
    );
    await waitFor(() =>
      expect(router?.state.location.pathname).toBe(
        "/plugin-repository-migrations",
      ),
    );
    expect(router?.state.location.search).toEqual({
      project: second,
    });
    const row = await screen.findByRole("row", { name: /legacy-connector/ });
    expect(
      mocks.listPluginRepositoryMigrations.mock.calls.map(
        ([request]) => request,
      ),
    ).toEqual([
      { search: "LEGACY-CONNECTOR" },
      { search: second },
      { search: "p-invoices" },
      { search: "INVOICE AUTOMATION" },
      { projectId: second },
    ]);
    expect(row).toHaveProperty("tabIndex", -1);
    expect(document.activeElement).toBe(row);
    expect(
      within(row).getByRole("button", { name: `Resolve project ${second}` }),
    ).toBeTruthy();
    fireEvent.click(screen.getByRole("link", { name: "Browse inventory" }));
    await waitFor(() => expect(router?.state.location.search).toEqual({}));
    await screen.findByText("No repositories on this page.");
  });

  it("shows that the inventory is being searched while a page is pending", async () => {
    const page = Promise.withResolvers<{ items: (typeof repository)[] }>();
    mocks.listPluginRepositoryMigrations.mockReturnValueOnce(page.promise);
    await renderWithSubmitCaptured();
    pressTheShortcut();
    typeAndDebounce("legacy-connector");
    expect(
      await within(palette()).findByText("Searching plugin repositories..."),
    ).toBeTruthy();
    page.resolve({ items: [repository] });
    await within(palette()).findByRole("option", {
      name: /fixture\/legacy-connector/,
    });
    expect(
      within(palette()).queryByText("Searching plugin repositories..."),
    ).toBeNull();
  });

  it("keeps the group and previous rows in place without allowing stale selection", async () => {
    const page = Promise.withResolvers<{ items: (typeof repository)[] }>();
    mocks.listPluginRepositoryMigrations
      .mockResolvedValueOnce({ items: [repository] })
      .mockReturnValueOnce(page.promise);
    await renderWithSubmitCaptured();
    pressTheShortcut();
    typeAndDebounce("legacy");
    const group = within(palette()).getByRole("group", {
      name: "Plugin repositories",
    });
    const oldResult = await within(group).findByRole("option", {
      name: /fixture\/legacy-connector/,
    });
    expect(oldResult.getAttribute("aria-disabled")).toBe("false");

    withSearchClock(() => {
      type("new search");
      expect(
        within(palette()).getByRole("group", { name: "Plugin repositories" }),
      ).toBe(group);
      expect(
        within(group).getByRole("option", {
          name: /fixture\/legacy-connector/,
        }),
      ).toBe(oldResult);
      expect(oldResult.getAttribute("aria-disabled")).toBe("true");
      fireEvent.click(oldResult);
      expect(palette()).toBeTruthy();
      expect(mocks.listPluginRepositoryMigrations).toHaveBeenCalledTimes(1);
      advanceSearchClock(200);
    });
    expect(mocks.listPluginRepositoryMigrations).toHaveBeenCalledTimes(2);
    expect(oldResult.getAttribute("aria-disabled")).toBe("true");
    page.resolve({ items: [] });
    expect(
      await within(group).findByText("No plugin repositories match."),
    ).toBeTruthy();
    expect(within(group).queryByRole("option")).toBeNull();
  });

  it("aborts an in-flight request when superseded or dismissed", async () => {
    const firstPage = Promise.withResolvers<{ items: (typeof repository)[] }>();
    const secondPage = Promise.withResolvers<{
      items: (typeof repository)[];
    }>();
    mocks.listPluginRepositoryMigrations
      .mockReturnValueOnce(firstPage.promise)
      .mockReturnValueOnce(secondPage.promise);
    await renderWithSubmitCaptured();
    pressTheShortcut();
    typeAndDebounce("legacy");
    const firstSignal: AbortSignal =
      mocks.listPluginRepositoryMigrations.mock.calls[0]![1];
    expect(firstSignal.aborted).toBe(false);
    withSearchClock(() => {
      type("new search");
      expect(firstSignal.aborted).toBe(true);
      advanceSearchClock(200);
    });
    const secondSignal: AbortSignal =
      mocks.listPluginRepositoryMigrations.mock.calls[1]![1];
    expect(secondSignal.aborted).toBe(false);
    pressTheShortcut();
    expect(secondSignal.aborted).toBe(true);
    firstPage.resolve({ items: [] });
    secondPage.resolve({ items: [] });
  });

  it("hides inaccessible repository results without breaking other search results", async () => {
    mocks.listPluginRepositoryMigrations.mockRejectedValueOnce(
      Object.assign(new Error("Forbidden"), { statusCode: 403 }),
    );
    await renderWithSubmitCaptured();
    pressTheShortcut();
    typeAndDebounce(ORG.name);
    await waitFor(() =>
      expect(
        within(palette()).queryByText("Searching plugin repositories..."),
      ).toBeNull(),
    );
    expect(
      within(palette()).queryByText("Could not search plugin repositories."),
    ).toBeNull();
    expect(
      await within(palette()).findByRole("option", {
        name: new RegExp(`^${ORG.name}`),
      }),
    ).toBeTruthy();
    expect(
      within(palette()).queryByRole("option", {
        name: new RegExp(`fixture/${ORG.name}`),
      }),
    ).toBeNull();
    expect(mocks.listPluginRepositoryMigrations).toHaveBeenCalledTimes(1);
  });
});
