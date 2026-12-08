import { QueryClient } from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AdminAIProduct } from "@gram/admin-client/models/components/adminaiproduct";
import type { AdminCIMDClientCandidate } from "@gram/admin-client/models/components/admincimdclientcandidate";
import type { AdminCIMDClientCandidateDetail } from "@gram/admin-client/models/components/admincimdclientcandidatedetail";
import { ServiceError } from "@gram/admin-client/models/errors/serviceerror";

import { routeTree } from "@/routeTree.gen";
import { renderRouteTree } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  getSession: vi.fn(),
  list: vi.fn(),
  get: vi.fn(),
  decide: vi.fn(),
  approve: vi.fn(),
  listProducts: vi.fn(),
  getProduct: vi.fn(),
}));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return { ...actual, getSession: mocks.getSession };
});
vi.mock(
  "@gram/admin-client/react-query/adminListCIMDClientCandidates.core",
  () => ({
    buildAdminListCIMDClientCandidatesQuery: (
      _client: unknown,
      request: unknown,
    ) => ({
      queryKey: [
        "@gram/admin-client",
        "admin",
        "listCIMDClientCandidates",
        request,
      ],
      queryFn: () => mocks.list(request),
    }),
  }),
);
vi.mock(
  "@gram/admin-client/react-query/adminGetCIMDClientCandidate.core",
  () => ({
    buildAdminGetCIMDClientCandidateQuery: (
      _client: unknown,
      request: { id: string },
    ) => ({
      queryKey: [
        "@gram/admin-client",
        "admin",
        "getCIMDClientCandidate",
        request,
      ],
      queryFn: () => mocks.get(request.id),
    }),
  }),
);
vi.mock("@gram/admin-client/funcs/adminApproveCIMDClientCandidate", () => ({
  adminApproveCIMDClientCandidate: async (
    _client: unknown,
    request: unknown,
  ) => {
    try {
      return { ok: true, value: await mocks.approve(request) };
    } catch (error) {
      return { ok: false, error };
    }
  },
}));
vi.mock("@gram/admin-client/react-query/adminListAIProducts.core", () => ({
  buildAdminListAIProductsQuery: (_client: unknown, request: unknown) => ({
    queryKey: ["@gram/admin-client", "admin", "listAIProducts", request],
    queryFn: () => mocks.listProducts(request),
  }),
}));
vi.mock("@gram/admin-client/react-query/adminGetAIProduct.core", () => ({
  buildAdminGetAIProductQuery: (_client: unknown, request: { id: string }) => ({
    queryKey: ["@gram/admin-client", "admin", "getAIProduct", request],
    queryFn: () => mocks.getProduct(request.id),
  }),
}));
vi.mock("@gram/admin-client/funcs/adminDecideCIMDClientCandidate", () => ({
  adminDecideCIMDClientCandidate: async (
    _client: unknown,
    request: unknown,
  ) => {
    try {
      return { ok: true, value: await mocks.decide(request) };
    } catch (error) {
      return { ok: false, error };
    }
  },
}));

const ID = "0190aaaa-0000-7000-8000-000000000001";

// Invented values only: this repository is public.
function aRow(
  overrides: Partial<AdminCIMDClientCandidate> = {},
): AdminCIMDClientCandidate {
  return {
    id: ID,
    url: "https://client.example.test/oauth/client.json",
    clientName: "Example Agent",
    status: "pending",
    firstSeenAt: new Date("2026-10-01T00:00:00Z"),
    lastSeenAt: new Date("2026-11-01T00:00:00Z"),
    issuerCount: 3,
    organizationCount: 2,
    platformWide: false,
    ...overrides,
  };
}

// Candidate fields and detail fields in one flat object, for short call sites.
function aCandidate({
  reason,
  reviewedBy,
  documentId,
  productId,
  productName,
  sightings,
  sightingsTruncated,
  ...candidate
}: Partial<AdminCIMDClientCandidate> &
  Partial<
    Omit<AdminCIMDClientCandidateDetail, "candidate">
  > = {}): AdminCIMDClientCandidateDetail {
  return {
    candidate: aRow({ platformWide: true, ...candidate }),
    reason,
    reviewedBy,
    documentId,
    productId,
    productName,
    sightingsTruncated: sightingsTruncated ?? false,
    sightings: sightings ?? [
      {
        userSessionIssuerId: "0190bbbb-0000-7000-8000-000000000001",
        issuerSlug: "shared-issuer",
        issuerDeleted: false,
        lastSeenAt: new Date("2026-11-01T00:00:00Z"),
      },
      {
        userSessionIssuerId: "0190bbbb-0000-7000-8000-000000000002",
        issuerSlug: "example-issuer",
        issuerDeleted: true,
        organizationId: "org_example",
        organizationName: "Example Org",
        organizationSlug: "example-org",
        lastSeenAt: new Date("2026-10-15T00:00:00Z"),
      },
    ],
  };
}

function aProductDetail(
  overrides: Partial<AdminAIProduct> = {},
): AdminAIProduct {
  return {
    id: "example-cli",
    displayName: "Example CLI",
    vendorKey: "example",
    bundleIds: [],
    binaries: [],
    configDirs: [],
    processNames: [],
    clientInfoNames: [],
    deleted: false,
    createdAt: new Date("2026-01-15T00:00:00Z"),
    updatedAt: new Date("2026-02-01T00:00:00Z"),
    revision: "2026-02-01T00:00:00.123456Z",
    blockedOrganizationCount: 0,
    documents: [],
    ...overrides,
  };
}

function serviceError(status: number, name: string): ServiceError {
  return new ServiceError(
    {
      name,
      id: "abc123",
      message: name,
      fault: false,
      temporary: false,
      timeout: false,
    },
    {
      response: new Response("{}", {
        status,
        headers: { "content-type": "application/json" },
      }),
      request: new Request("https://admin.example.test/"),
      body: "{}",
    },
  );
}

beforeEach(() => {
  for (const mock of Object.values(mocks)) mock.mockReset();
  mocks.getSession.mockResolvedValue({
    email: "ops@example.test",
    name: "Ops",
  });
  mocks.list.mockResolvedValue({
    candidates: [
      aRow(),
      aRow({
        id: "0190aaaa-0000-7000-8000-000000000002",
        url: "https://nameless.example.test/client.json",
        clientName: "   ",
        organizationCount: 1,
        issuerCount: 1,
        platformWide: true,
      }),
    ],
    truncated: false,
  });
  mocks.get.mockResolvedValue(aCandidate());
  mocks.listProducts.mockResolvedValue({
    products: [
      {
        id: "example-cli",
        displayName: "Example CLI",
        vendorKey: "example",
        documentCount: 1,
        deleted: false,
        updatedAt: new Date("2026-02-01T00:00:00Z"),
      },
    ],
    truncated: false,
  });
  mocks.getProduct.mockResolvedValue(aProductDetail());
});

afterEach(() => {
  cleanup();
});

describe("CandidateList", () => {
  it("lists pending clients with their reach and keeps defaults out of the address", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review",
    });

    expect(await screen.findByText("Example Agent")).toBeTruthy();
    expect(router.state.location.searchStr).toBe("");
    expect(
      screen.getByText(
        "Each client presented a client_id (CIMD URL) at MCP sign-in that no catalog CIMD matches, and an issuer that doesn't require catalog clients admitted it. Clients seen by the most organizations come first.",
      ),
    ).toBeTruthy();
    expect(screen.queryByRole("columnheader", { name: "Decided" })).toBeNull();
    expect(mocks.list).toHaveBeenCalledWith({
      status: "pending",
      q: undefined,
    });
    // A blank name falls back to the URL, so the link still has a name.
    expect(
      screen
        .getByRole("link", {
          name: "https://nameless.example.test/client.json",
        })
        .getAttribute("href"),
    ).toBe("/ai-clients/review/0190aaaa-0000-7000-8000-000000000002");
    expect(screen.getByText("Platform-wide")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Example Agent" }).getAttribute("href"),
    ).toBe(`/ai-clients/review/${ID}`);

    fireEvent.change(screen.getByLabelText("Search clients"), {
      target: { value: "exa" },
    });
    await waitFor(() =>
      expect(mocks.list).toHaveBeenLastCalledWith({
        status: "pending",
        q: "exa",
      }),
    );
    expect(router.state.location.search).toEqual({ q: "exa" });
  });

  it("filters by review state through the address", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review",
    });
    await screen.findByText("Example Agent");

    const states = screen.getByRole("group", { name: "Review state" });
    expect(
      within(states)
        .getByRole("button", { name: "Waiting for review" })
        .getAttribute("aria-pressed"),
    ).toBe("true");
    fireEvent.click(within(states).getByRole("button", { name: "Dismissed" }));
    await waitFor(() =>
      expect(mocks.list).toHaveBeenLastCalledWith({
        status: "dismissed",
        q: undefined,
      }),
    );
    expect(router.state.location.search).toEqual({ status: "dismissed" });
  });

  it("lists decided clients in the server's order with their decision dates", async () => {
    const newer = new Date("2026-11-20T12:00:00Z");
    const older = new Date("2026-10-03T12:00:00Z");
    mocks.list.mockResolvedValue({
      candidates: [
        aRow({ status: "dismissed", reviewedAt: newer }),
        aRow({
          id: "0190aaaa-0000-7000-8000-000000000003",
          url: "https://older.example.test/client.json",
          clientName: "Older Agent",
          status: "dismissed",
          reviewedAt: older,
        }),
      ],
      truncated: false,
    });
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review?status=dismissed",
    });

    await screen.findByText("Example Agent");
    const headers = screen
      .getAllByRole("columnheader")
      .map((cell) => cell.textContent);
    expect(headers.at(-1)).toBe("Decided");
    const rows = screen.getAllByRole("row").slice(1);
    expect(
      rows.map((row) => within(row).getAllByRole("link").at(0)?.textContent),
    ).toEqual(["Example Agent", "Older Agent"]);
    expect(
      rows.map((row) => within(row).getAllByRole("cell").at(-1)?.textContent),
    ).toEqual([newer.toLocaleDateString(), older.toLocaleDateString()]);
    expect(
      screen.getByText(
        "These clients were dismissed and won't be added to the catalog. The most recent decisions come first.",
      ),
    ).toBeTruthy();
  });

  it("describes each decided state accurately", async () => {
    mocks.list.mockResolvedValue({ candidates: [], truncated: false });
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review?status=approved",
    });

    expect(
      await screen.findByText(
        "These clients were approved and added to the catalog. The most recent decisions come first.",
      ),
    ).toBeTruthy();
  });

  it("ignores an unknown state in the address", async () => {
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review?status=bogus&q=agent",
    });

    await waitFor(() =>
      expect(mocks.list).toHaveBeenCalledWith({
        status: "pending",
        q: "agent",
      }),
    );
  });

  it("says when nothing waits for review", async () => {
    mocks.list.mockResolvedValue({ candidates: [], truncated: false });
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/review" });

    expect(
      await screen.findByText(
        "Nothing to review. A client shows up here when it presents a client_id (CIMD URL) at MCP sign-in that no catalog CIMD matches, and an issuer that doesn't require catalog clients admits it.",
      ),
    ).toBeTruthy();
  });

  it("says when nothing matches a search", async () => {
    mocks.list.mockResolvedValue({ candidates: [], truncated: false });
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review?q=zzz",
    });

    expect(await screen.findByText('No clients match "zzz".')).toBeTruthy();
  });

  it("says when the list is cut short", async () => {
    mocks.list.mockResolvedValue({ candidates: [aRow()], truncated: true });
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/review" });

    expect(
      await screen.findByText(
        "Only the first 1 clients are shown. Search to find the rest.",
      ),
    ).toBeTruthy();
  });

  it("keeps the platform-wide badge with the client, not in the counts", async () => {
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/review" });
    await screen.findByText("Example Agent");

    const badge = screen.getByText("Platform-wide");
    const row = badge.closest("tr");
    expect(row).not.toBeNull();
    const cells = within(row!).getAllByRole("cell");
    expect(cells[0]?.contains(badge)).toBe(true);
    expect(cells[1]?.textContent).toBe("1");
  });

  it("shows a dash when only deleted issuers saw a client", async () => {
    mocks.list.mockResolvedValue({
      candidates: [aRow({ organizationCount: 0, issuerCount: 0 })],
      truncated: false,
    });
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/review" });
    await screen.findByText("Example Agent");

    const row = screen.getByText("Example Agent").closest("tr")!;
    const cells = within(row).getAllByRole("cell");
    for (const cell of [cells[1]!, cells[2]!]) {
      expect(cell.textContent).toBe("–Only seen by issuers that were deleted.");
      expect(cell.querySelector("[title]")?.getAttribute("title")).toBe(
        "Only seen by issuers that were deleted.",
      );
    }
  });

  it("switches state from the phone-width select", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review",
    });
    await screen.findByText("Example Agent");

    const picker = screen.getByRole("combobox", { name: "Review state" });
    expect(picker.textContent).toBe("Waiting for review");
    fireEvent.keyDown(picker, { key: "ArrowDown" });
    const options = await screen.findAllByRole("option");
    fireEvent.click(
      options.find((option) => option.textContent === "Dismissed")!,
    );

    await waitFor(() =>
      expect(router.state.location.search).toEqual({ status: "dismissed" }),
    );
  });

  it("lets a long unmatched search wrap so Clear search stays in view", async () => {
    mocks.list.mockResolvedValue({ candidates: [], truncated: false });
    const long = `https://${"x".repeat(200)}.example.test/client.json`;
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review?q=${encodeURIComponent(long)}`,
    });

    const message = await screen.findByText(`No clients match "${long}".`);
    expect(message.className).toContain("break-all");
    expect(message.className).toContain("whitespace-normal");
    expect(message.closest("td")?.className).toContain("whitespace-normal");
    expect(screen.getByRole("button", { name: "Clear search" })).toBeTruthy();
  });

  it("shows the address once when the name is the address", async () => {
    const url = "https://same.example.test/client.json";
    mocks.list.mockResolvedValue({
      candidates: [aRow({ url, clientName: url })],
      truncated: false,
    });
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/review" });

    expect(await screen.findByRole("link", { name: url })).toBeTruthy();
    expect(screen.getAllByText(url)).toHaveLength(1);
  });

  it("clears a search that matches nothing", async () => {
    mocks.list.mockImplementation(async ({ q }: { q?: string }) => ({
      candidates: q ? [] : [aRow()],
      truncated: false,
    }));
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review?q=zzz",
    });

    fireEvent.click(
      await screen.findByRole("button", { name: "Clear search" }),
    );
    await waitFor(() => expect(router.state.location.search).toEqual({}));
    expect(await screen.findByText("Example Agent")).toBeTruthy();
    expect(
      (screen.getByLabelText("Search clients") as HTMLInputElement).value,
    ).toBe("");
  });

  it("keeps the rows it has when a refresh fails", async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review",
      queryClient,
    });
    await screen.findByText("Example Agent");

    mocks.list.mockRejectedValue(new Error("boom"));
    await act(() =>
      queryClient.refetchQueries({
        queryKey: ["@gram/admin-client", "admin", "listCIMDClientCandidates"],
      }),
    );

    expect(
      await screen.findByText("Couldn't refresh the client review queue."),
    ).toBeTruthy();
    expect(screen.getByText("Example Agent")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("says it is updating while new filters load", async () => {
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/review" });
    await screen.findByText("Example Agent");
    mocks.list.mockReturnValue(new Promise(() => {}));

    fireEvent.change(screen.getByLabelText("Search clients"), {
      target: { value: "exa" },
    });
    expect((await screen.findByRole("status")).textContent).toBe(
      "Updating results…",
    );
  });

  it("offers a retry when the list fails", async () => {
    mocks.list.mockRejectedValue(new Error("boom"));
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/review" });

    expect(
      await screen.findByText(/Couldn't load the client review queue/),
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });
});

describe("AI clients section", () => {
  // The sidebar's own entry, not the breadcrumb's link of the same name.
  function sidebarEntry(): HTMLElement {
    const entry = screen
      .getAllByRole("link", { name: "AI clients" })
      .find((link) => link.hasAttribute("data-active"));
    if (!entry) throw new Error("no sidebar entry for AI clients");
    return entry;
  }

  it("puts both lists under one title with route-backed tabs", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/review?q=agent",
    });
    await screen.findByText("Example Agent");

    expect(
      screen.getByRole("heading", { name: "AI clients", level: 1 }),
    ).toBeTruthy();
    const views = screen.getByRole("navigation", { name: "AI client views" });
    const products = within(views).getByRole("link", { name: "AI products" });
    const review = within(views).getByRole("link", {
      name: "Client review queue",
    });
    expect(products.getAttribute("href")).toBe("/ai-clients/products");
    expect(review.getAttribute("href")).toBe("/ai-clients/review?q=agent");
    expect(review.getAttribute("aria-current")).toBe("page");
    fireEvent.click(review);
    await waitFor(() =>
      expect(router.state.location.search).toMatchObject({ q: "agent" }),
    );
    expect(products.getAttribute("aria-current")).toBeNull();
    expect(sidebarEntry().getAttribute("data-active")).toBe("true");
    expect(
      screen.queryByRole("link", { name: "AI client review queue" }),
    ).toBeNull();

    fireEvent.click(products);
    await waitFor(() =>
      expect(router.state.location.pathname).toBe("/ai-clients/products"),
    );
    expect(sidebarEntry().getAttribute("data-active")).toBe("true");
  });

  it("keeps the section lit and drops the tabs on a client page", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    expect(
      screen.queryByRole("navigation", { name: "AI client views" }),
    ).toBeNull();
    expect(sidebarEntry().getAttribute("data-active")).toBe("true");
  });
});

describe("CandidateDetail", () => {
  it("puts the decisions in the header and the evidence first", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    const heading = await screen.findByRole("heading", {
      name: "Example Agent",
      level: 1,
    });

    const header = heading.parentElement!.parentElement!;
    expect(
      within(header).getByRole("button", { name: "Dismiss" }),
    ).toBeTruthy();
    expect(
      within(header).getByRole("button", { name: "Mark customer-specific" }),
    ).toBeTruthy();
    expect(
      within(header).getByRole("button", { name: "Approve" }),
    ).toBeTruthy();
    expect(within(header).getByText("Waiting for review")).toBeTruthy();
    expect(
      screen.getByText(
        "This client presented this CIMD URL as its client_id at MCP sign-in and is waiting for review. Approve runs a live check, then adds an enabled exact-URL CIMD to an AI product, or links the AI product's existing CIMD with this URL and leaves it on or off. Dismiss tests or unwanted clients. Choose customer-specific for a client built for one customer.",
      ),
    ).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Decision" })).toBeNull();
    expect(
      screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent),
    ).toEqual(["Overview", "Where this client was seen"]);
  });

  it("says when only deleted issuers saw a client", async () => {
    mocks.get.mockResolvedValue(
      aCandidate({ organizationCount: 0, issuerCount: 0, platformWide: false }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    expect(
      screen.getByText("Only seen by issuers that were deleted."),
    ).toBeTruthy();
    expect(screen.queryByText("0 organizations, 0 issuers")).toBeNull();
  });

  it("returns focus to the opener on cancel and escape", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    const dismiss = screen.getByRole("button", { name: "Dismiss" });
    dismiss.focus();
    fireEvent.click(dismiss);
    let dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(document.activeElement).toBe(dismiss);

    const mark = screen.getByRole("button", { name: "Mark customer-specific" });
    fireEvent.click(mark);
    dialog = await screen.findByRole("dialog");
    fireEvent.keyDown(dialog, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(mark));
  });

  it("moves focus to the heading once a decision is saved", async () => {
    mocks.decide.mockResolvedValue(aCandidate({ status: "customer_specific" }));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    const heading = await screen.findByRole("heading", {
      name: "Example Agent",
      level: 1,
    });

    fireEvent.click(
      screen.getByRole("button", { name: "Mark customer-specific" }),
    );
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Mark customer-specific" }),
    );

    await screen.findByText("Decision saved.");
    await waitFor(() => expect(document.activeElement).toBe(heading));
  });

  it("keeps the confirm dialog within a phone screen", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.className).toContain("max-h-[85dvh]");
    expect(dialog.className).toContain("grid-cols-1");
    expect(dialog.className).toContain("overflow-y-auto");
  });

  it("does not take focus from another client after a late save", async () => {
    const OTHER = "0190aaaa-0000-7000-8000-000000000009";
    mocks.get.mockImplementation(async (id: string) =>
      id === OTHER
        ? aCandidate({ id: OTHER, clientName: "Other Agent" })
        : aCandidate(),
    );
    let finishDecide: (
      value: AdminCIMDClientCandidateDetail,
    ) => void = () => {};
    mocks.decide.mockReturnValue(
      new Promise<AdminCIMDClientCandidateDetail>((resolve) => {
        finishDecide = resolve;
      }),
    );
    const { router } = await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${OTHER}`,
    });
    await screen.findByRole("heading", { name: "Other Agent", level: 1 });
    await act(() =>
      router.navigate({
        to: "/ai-clients/review/$candidateId",
        params: { candidateId: ID },
      }),
    );
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(
      screen.getByRole("button", { name: "Mark customer-specific" }),
    );
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Mark customer-specific" }),
    );
    await waitFor(() => expect(mocks.decide).toHaveBeenCalled());

    await act(async () => {
      router.history.back();
    });
    await screen.findByRole("heading", { name: "Other Agent", level: 1 });
    const dismiss = await screen.findByRole("button", { name: "Dismiss" });
    dismiss.focus();

    await act(async () => {
      finishDecide(aCandidate({ status: "customer_specific" }));
      await new Promise<void>((resolve) => {
        setTimeout(() => resolve(), 20);
      });
    });
    expect(document.activeElement).toBe(dismiss);
  });

  it("shows that it is saving and hides the close button", async () => {
    mocks.decide.mockReturnValue(new Promise(() => {}));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(
      screen.getByRole("button", { name: "Mark customer-specific" }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByRole("button", { name: "Close" })).toBeTruthy();
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Mark customer-specific" }),
    );

    expect(
      await within(dialog).findByRole("button", { name: "Saving…" }),
    ).toBeTruthy();
    expect(within(dialog).queryByRole("button", { name: "Close" })).toBeNull();
    expect(
      (
        within(dialog).getByRole("button", {
          name: "Cancel",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
  });

  it("shows reach and the issuers that saw the client", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });

    expect(
      await screen.findByRole("heading", { name: "Example Agent", level: 1 }),
    ).toBeTruthy();
    expect(mocks.get).toHaveBeenCalledWith(ID);
    expect(screen.getByText("Waiting for review")).toBeTruthy();
    expect(screen.getByText("2 organizations, 3 issuers")).toBeTruthy();
    expect(
      screen.getAllByText("https://client.example.test/oauth/client.json"),
    ).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Copy CIMD URL" })).toBeTruthy();
    expect(
      screen.getByText(
        "Also seen by a shared Speakeasy sign-in that is not tied to one organization.",
      ),
    ).toBeTruthy();
    expect(screen.getByText("shared-issuer")).toBeTruthy();
    expect(screen.getByText("Deleted")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Example Org" }).getAttribute("href"),
    ).toBe("/organizations/org_example");
  });

  it("dismisses only with a reason and after confirming", async () => {
    mocks.decide.mockResolvedValue(
      aCandidate({
        status: "dismissed",
        reason: "Test noise",
        reviewedBy: "user:staff-a",
        reviewedAt: new Date("2026-11-02T00:00:00Z"),
      }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByRole("heading", { name: "Dismiss Example Agent?" }),
    ).toBeTruthy();
    expect(
      within(dialog).getByText("https://client.example.test/oauth/client.json"),
    ).toBeTruthy();
    expect(
      within(dialog).getByText(
        "Seen by 2 organizations, 3 issuers, including a shared Speakeasy sign-in.",
      ),
    ).toBeTruthy();
    expect(
      within(dialog).getByText(
        "This client won't be added to the shared catalog or return for review. You can't undo this.",
      ),
    ).toBeTruthy();
    const confirm = within(dialog).getByRole("button", { name: "Dismiss" });
    expect((confirm as HTMLButtonElement).disabled).toBe(true);

    fireEvent.change(within(dialog).getByLabelText("Reason (required)"), {
      target: { value: "  Test noise " },
    });
    expect((confirm as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(confirm);

    await waitFor(() =>
      expect(mocks.decide).toHaveBeenCalledWith({
        id: ID,
        decision: "dismissed",
        reason: "Test noise",
      }),
    );
    expect(await screen.findByText("Decision saved.")).toBeTruthy();
    expect(screen.getAllByText("Dismissed").length).toBeGreaterThan(0);
    expect(screen.getByText("Test noise")).toBeTruthy();
    expect(screen.getByText("Staff ID user:staff-a")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Dismiss" })).toBeNull();
  });

  it("marks a client customer-specific without a note", async () => {
    mocks.decide.mockResolvedValue(aCandidate({ status: "customer_specific" }));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(
      screen.getByRole("button", { name: "Mark customer-specific" }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByRole("heading", {
        name: "Mark Example Agent customer-specific?",
      }),
    ).toBeTruthy();
    expect(
      within(dialog).getByText(
        "This client belongs to one customer. It stays out of the shared catalog and won't return for review. You can't undo this.",
      ),
    ).toBeTruthy();
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Mark customer-specific" }),
    );

    await waitFor(() =>
      expect(mocks.decide).toHaveBeenCalledWith({
        id: ID,
        decision: "customer_specific",
        reason: undefined,
      }),
    );
    expect(
      (await screen.findAllByText("Customer-specific")).length,
    ).toBeGreaterThan(0);
  });

  it("starts each decision with an empty reason", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    let dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Reason (required)"), {
      target: { value: "typed for dismiss" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

    fireEvent.click(
      screen.getByRole("button", { name: "Mark customer-specific" }),
    );
    dialog = await screen.findByRole("dialog");
    expect(
      (within(dialog).getByLabelText("Note (optional)") as HTMLTextAreaElement)
        .value,
    ).toBe("");
  });

  it("says when the issuers that saw a client are gone", async () => {
    mocks.get.mockResolvedValue(aCandidate({ sightings: [] }));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });

    expect(
      await screen.findByText(
        "The issuers that saw this client no longer exist.",
      ),
    ).toBeTruthy();
    expect(screen.getByText("CIMD URL")).toBeTruthy();
  });

  it("calls a client with a blank name unnamed and shows its address", async () => {
    mocks.get.mockResolvedValue(aCandidate({ clientName: "  " }));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });

    expect(
      await screen.findByRole("heading", { name: "Unnamed client", level: 1 }),
    ).toBeTruthy();
    expect(
      screen.getByText("https://client.example.test/oauth/client.json"),
    ).toBeTruthy();
    expect(screen.getAllByText("Unnamed client").length).toBe(2);
  });

  it("drops an open dialog when history moves to another cached client", async () => {
    const OTHER = "0190aaaa-0000-7000-8000-000000000009";
    mocks.get.mockImplementation(async (id: string) =>
      id === OTHER
        ? aCandidate({ id: OTHER, clientName: "Other Agent" })
        : aCandidate(),
    );
    const { router } = await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${OTHER}`,
    });
    await screen.findByRole("heading", { name: "Other Agent", level: 1 });
    await act(() =>
      router.navigate({
        to: "/ai-clients/review/$candidateId",
        params: { candidateId: ID },
      }),
    );
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Reason (required)"), {
      target: { value: "meant for the first client" },
    });

    await act(async () => {
      router.history.back();
    });
    await screen.findByRole("heading", { name: "Other Agent", level: 1 });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(mocks.decide).not.toHaveBeenCalled();
  });

  it("keeps the decision when an older read lands after it", async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
      queryClient,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    let finishRead: (value: AdminCIMDClientCandidateDetail) => void = () => {};
    mocks.get.mockReturnValue(
      new Promise<AdminCIMDClientCandidateDetail>((resolve) => {
        finishRead = resolve;
      }),
    );
    void queryClient.refetchQueries({
      queryKey: ["@gram/admin-client", "admin", "getCIMDClientCandidate"],
    });
    await waitFor(() => expect(mocks.get).toHaveBeenCalledTimes(2));

    mocks.decide.mockResolvedValue(aCandidate({ status: "customer_specific" }));
    fireEvent.click(
      screen.getByRole("button", { name: "Mark customer-specific" }),
    );
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Mark customer-specific" }),
    );
    expect(await screen.findByText("Decision saved.")).toBeTruthy();

    await act(async () => {
      finishRead(aCandidate());
      // Let the read's promise chain settle before looking.
      await new Promise<void>((resolve) => {
        setTimeout(() => resolve(), 20);
      });
    });
    expect(screen.getAllByText("Customer-specific").length).toBeGreaterThan(0);
    expect(
      screen.queryByRole("button", { name: "Mark customer-specific" }),
    ).toBeNull();
  });

  it("shows the decision when the address spells the ID in capitals", async () => {
    mocks.decide.mockResolvedValue(
      aCandidate({ status: "dismissed", reason: "Test noise" }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID.toUpperCase()}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Reason (required)"), {
      target: { value: "Test noise" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Dismiss" }));

    expect(await screen.findByText("Decision saved.")).toBeTruthy();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.getAllByText("Dismissed").length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "Dismiss" })).toBeNull();
  });

  it("refetches a list whose first read started before a decision landed", async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const { router } = await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
      queryClient,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    let finishDecision: (
      value: AdminCIMDClientCandidateDetail,
    ) => void = () => {};
    mocks.decide.mockReturnValue(
      new Promise<AdminCIMDClientCandidateDetail>((resolve) => {
        finishDecision = resolve;
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Reason (required)"), {
      target: { value: "Test noise" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Dismiss" }));
    await waitFor(() => expect(mocks.decide).toHaveBeenCalledTimes(1));

    let finishStaleRead: (value: {
      candidates: AdminCIMDClientCandidate[];
      truncated: boolean;
    }) => void = () => {};
    mocks.list.mockReset();
    mocks.list
      .mockReturnValueOnce(
        new Promise((resolve) => {
          finishStaleRead = resolve;
        }),
      )
      .mockResolvedValue({
        candidates: [
          aRow({
            id: "0190aaaa-0000-7000-8000-000000000003",
            clientName: "Other Agent",
          }),
        ],
        truncated: false,
      });
    await act(() =>
      router.navigate({ to: "/ai-clients/review", search: { q: "agent" } }),
    );
    await waitFor(() => expect(mocks.list).toHaveBeenCalledTimes(1));

    await act(async () => {
      finishDecision(aCandidate({ status: "dismissed", reason: "Test noise" }));
    });
    await act(async () => {
      finishStaleRead({ candidates: [aRow()], truncated: false });
      await new Promise<void>((resolve) => {
        setTimeout(() => resolve(), 20);
      });
    });

    expect(await screen.findByText("Other Agent")).toBeTruthy();
    expect(screen.queryByText("Example Agent")).toBeNull();
  });

  it("refetches a product list whose first read started before an approval", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    let finishApproval: (
      value: AdminCIMDClientCandidateDetail,
    ) => void = () => {};
    mocks.approve.mockReturnValue(
      new Promise<AdminCIMDClientCandidateDetail>((resolve) => {
        finishApproval = resolve;
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("radio", { name: "New AI product" }),
    );
    fireEvent.change(within(dialog).getByLabelText("Vendor key"), {
      target: { value: "example-vendor" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(mocks.approve).toHaveBeenCalledTimes(1));

    let finishStaleRead: (value: {
      products: unknown[];
      truncated: boolean;
    }) => void = () => {};
    mocks.listProducts.mockReset();
    mocks.listProducts
      .mockReturnValueOnce(
        new Promise((resolve) => {
          finishStaleRead = resolve;
        }),
      )
      .mockResolvedValue({
        products: [
          {
            id: "example-agent",
            displayName: "Example Agent Product",
            vendorKey: "example-vendor",
            documentCount: 1,
            deleted: false,
            updatedAt: new Date("2026-02-01T00:00:00Z"),
          },
        ],
        truncated: false,
      });
    // Showing deleted products keeps this list's key apart from the picker's.
    await act(() =>
      router.navigate({
        to: "/ai-clients/products",
        search: { deleted: true },
      }),
    );
    await waitFor(() => expect(mocks.listProducts).toHaveBeenCalledTimes(1));

    await act(async () => {
      finishApproval(
        aCandidate({ status: "approved", productId: "example-agent" }),
      );
    });
    await act(async () => {
      finishStaleRead({ products: [], truncated: false });
      await new Promise<void>((resolve) => {
        setTimeout(() => resolve(), 20);
      });
    });

    expect(await screen.findByText("Example Agent Product")).toBeTruthy();
  });

  it("cancelling sends nothing", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(mocks.decide).not.toHaveBeenCalled();
  });

  it("shows the other decision when someone decided first", async () => {
    mocks.decide.mockRejectedValue(serviceError(409, "conflict"));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });
    mocks.get.mockResolvedValue(aCandidate({ status: "customer_specific" }));

    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.change(within(dialog).getByLabelText("Reason (required)"), {
      target: { value: "noise" },
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Dismiss" }));

    expect(
      await screen.findByText("This client was already decided."),
    ).toBeTruthy();
    expect(
      (await screen.findAllByText("Customer-specific")).length,
    ).toBeGreaterThan(0);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("keeps the dialog open with the error when saving fails", async () => {
    mocks.decide.mockRejectedValue(new Error("boom"));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(
      screen.getByRole("button", { name: "Mark customer-specific" }),
    );
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Mark customer-specific" }),
    );

    expect(
      await within(dialog).findByText(/Could not save the decision/),
    ).toBeTruthy();
  });

  it("approves a client onto an existing product from the revision it chose", async () => {
    mocks.approve.mockResolvedValue(
      aCandidate({
        status: "approved",
        reviewedAt: new Date("2026-11-02T00:00:00Z"),
        reviewedBy: "user:staff",
        documentId: "0190cccc-0000-7000-8000-000000000001",
        productId: "example-cli",
        productName: "Example CLI",
      }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    const heading = await screen.findByRole("heading", {
      name: "Example Agent",
      level: 1,
    });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Approve Example Agent?",
    });
    expect(dialog.textContent).toContain(
      "https://client.example.test/oauth/client.json",
    );
    expect(dialog.textContent).toContain("Seen by 2 organizations");
    const approve = within(dialog).getByRole("button", { name: "Approve" });
    expect(approve.hasAttribute("disabled")).toBe(true);

    fireEvent.change(within(dialog).getByLabelText("Search AI products"), {
      target: { value: "exam" },
    });
    await waitFor(() =>
      expect(mocks.listProducts).toHaveBeenLastCalledWith({
        query: "exam",
        includeDeleted: false,
      }),
    );
    fireEvent.click(
      await within(dialog).findByRole("radio", { name: /Example CLI/ }),
    );
    expect(
      await within(dialog).findByText(
        /Approving adds an enabled exact-URL CIMD to Example CLI\. Within about a minute it takes precedence for this client_id: issuers that only admit catalog clients admit it, and MCP sign-in attributes it to Example CLI, even if a URL pattern already matched it\./,
      ),
    ).toBeTruthy();
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));
    fireEvent.click(approve);

    expect(await screen.findByText("Client approved.")).toBeTruthy();
    expect(mocks.approve).toHaveBeenCalledWith({
      id: ID,
      productId: "example-cli",
      revision: "2026-02-01T00:00:00.123456Z",
    });
    await waitFor(() => expect(document.activeElement).toBe(heading));
    expect(
      screen.getByRole("link", { name: "Example CLI" }).getAttribute("href"),
    ).toBe("/ai-clients/products/example-cli");
    expect(screen.queryByRole("button", { name: "Approve" })).toBeNull();
  });

  it("fills the ID from the name until staff type their own", async () => {
    mocks.approve.mockResolvedValue(
      aCandidate({ status: "approved", productId: "demo-agent-2" }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });
    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("radio", { name: "New AI product" }),
    );
    const id = within(dialog).getByLabelText("ID") as HTMLInputElement;
    const type = (label: string, value: string): void => {
      fireEvent.change(within(dialog).getByLabelText(label), {
        target: { value },
      });
    };
    // Generated from the client name the form starts with.
    expect(id.value).toBe("example-agent");

    type("Name", "Demo Agent!");
    expect(id.value).toBe("demo-agent");
    type("Name", "!!!");
    expect(id.value).toBe("");
    type("Name", "Demo Agent");
    expect(id.value).toBe("demo-agent");

    type("ID", "demo-agent-2");
    type("Name", "Demo Agent Two");
    expect(id.value).toBe("demo-agent-2");

    type("Vendor key", "democo");
    fireEvent.click(within(dialog).getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(mocks.approve).toHaveBeenCalledWith({
        id: ID,
        newProduct: {
          id: "demo-agent-2",
          vendorKey: "democo",
          displayName: "Demo Agent Two",
        },
      }),
    );
  });

  it("follows the name again after the ID is cleared", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });
    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("radio", { name: "New AI product" }),
    );
    const id = within(dialog).getByLabelText("ID") as HTMLInputElement;
    const type = (label: string, value: string): void => {
      fireEvent.change(within(dialog).getByLabelText(label), {
        target: { value },
      });
    };
    type("ID", "custom-id");
    type("Name", "Demo Agent");
    expect(id.value).toBe("custom-id");
    type("ID", "");
    type("Name", "Demo Agent Three");
    expect(id.value).toBe("demo-agent-three");
    // The vendor key is never generated.
    expect(
      (within(dialog).getByLabelText("Vendor key") as HTMLInputElement).value,
    ).toBe("");
  });

  it("approves onto a new product named after the client", async () => {
    mocks.approve.mockResolvedValue(
      aCandidate({ status: "approved", productId: "example-agent" }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("radio", { name: "New AI product" }),
    );
    expect(
      (within(dialog).getByLabelText("Name") as HTMLInputElement).value,
    ).toBe("Example Agent");
    expect(
      (within(dialog).getByLabelText("ID") as HTMLInputElement).value,
    ).toBe("example-agent");
    // Vendor starts empty, as in the new product dialog.
    expect(
      (within(dialog).getByLabelText("Vendor key") as HTMLInputElement).value,
    ).toBe("");
    const approve = within(dialog).getByRole("button", { name: "Approve" });
    expect(approve.hasAttribute("disabled")).toBe(true);
    fireEvent.change(within(dialog).getByLabelText("Vendor key"), {
      target: { value: "example-vendor" },
    });
    fireEvent.click(approve);

    expect(await screen.findByText("Client approved.")).toBeTruthy();
    expect(mocks.approve).toHaveBeenCalledWith({
      id: ID,
      newProduct: {
        id: "example-agent",
        vendorKey: "example-vendor",
        displayName: "Example Agent",
      },
    });
  });

  it("says when the product lists the address but it is turned off", async () => {
    mocks.getProduct.mockResolvedValue(
      aProductDetail({
        documents: [
          {
            id: "0190dddd-0000-7000-8000-000000000001",
            url: "https://client.example.test/oauth/client.json",
            displayName: "Example sign-in",
            enabled: false,
            isPattern: false,
            deleted: false,
            createdAt: new Date("2026-01-15T00:00:00Z"),
            updatedAt: new Date("2026-01-15T00:00:00Z"),
          },
        ],
      }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      await within(dialog).findByRole("radio", { name: /Example CLI/ }),
    );
    expect(
      await within(dialog).findByText(
        "Example CLI already has a CIMD with this URL, and it is off. Approving keeps it off. Turn it on from the AI product's page so issuers that only admit catalog clients admit this client.",
        { exact: false },
      ),
    ).toBeTruthy();
    expect(within(dialog).queryByText(/within about a minute/)).toBeNull();
    await waitFor(() =>
      expect(
        within(dialog)
          .getByRole("button", { name: "Approve" })
          .hasAttribute("disabled"),
      ).toBe(false),
    );
  });

  it("says approving links an existing CIMD that is already on", async () => {
    mocks.getProduct.mockResolvedValue(
      aProductDetail({
        documents: [
          {
            id: "0190dddd-0000-7000-8000-000000000002",
            url: "https://client.example.test/oauth/client.json",
            displayName: "Example sign-in",
            enabled: true,
            isPattern: false,
            deleted: false,
            createdAt: new Date("2026-01-15T00:00:00Z"),
            updatedAt: new Date("2026-01-15T00:00:00Z"),
          },
        ],
      }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      await within(dialog).findByRole("radio", { name: /Example CLI/ }),
    );
    expect(
      await within(dialog).findByText(
        "Example CLI already has a CIMD with this URL, and it is on. Approving links the client to that existing CIMD and records the check.",
        { exact: false },
      ),
    ).toBeTruthy();
    expect(dialog.textContent).not.toMatch(/adds an enabled|start admitting/);
  });

  it("cuts a long client name to the product name limit", async () => {
    const long = `${"a".repeat(127)}😀b`;
    mocks.get.mockResolvedValue(aCandidate({ clientName: long }));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: long, level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("radio", { name: "New AI product" }),
    );
    expect(
      (within(dialog).getByLabelText("Name") as HTMLInputElement).value,
    ).toBe(`${"a".repeat(127)}😀`);
    // An unbroken name wraps rather than scrolling the dialog sideways.
    expect(
      within(dialog).getByText(/adds an enabled exact-URL CIMD to a{127}/)
        .className,
    ).toContain("[overflow-wrap:anywhere]");
  });

  it("limits a typed product name by characters, not UTF-16 units", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("radio", { name: "New AI product" }),
    );
    const nameInput = within(dialog).getByLabelText("Name");
    expect(nameInput.hasAttribute("maxlength")).toBe(false);
    fireEvent.change(within(dialog).getByLabelText("Vendor key"), {
      target: { value: "example-vendor" },
    });
    const approve = within(dialog).getByRole("button", { name: "Approve" });

    fireEvent.change(nameInput, {
      target: { value: `${"a".repeat(127)}😀` },
    });
    expect(approve.hasAttribute("disabled")).toBe(false);
    fireEvent.change(nameInput, { target: { value: "a".repeat(129) } });
    expect(approve.hasAttribute("disabled")).toBe(true);
    expect(nameInput.getAttribute("aria-invalid")).toBe("true");
  });

  it("shows the ID rule when no usable ID can be suggested", async () => {
    mocks.get.mockResolvedValue(aCandidate({ clientName: "日本語" }));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "日本語", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      within(dialog).getByRole("radio", { name: "New AI product" }),
    );
    const id = within(dialog).getByLabelText("ID");
    expect((id as HTMLInputElement).value).toBe("");
    const rule = document.getElementById(id.getAttribute("aria-describedby")!);
    expect(rule?.textContent).toContain(
      "Lowercase letters, digits and hyphens",
    );

    fireEvent.change(id, { target: { value: "Bad ID" } });
    expect(id.getAttribute("aria-invalid")).toBe("true");
    expect(
      within(dialog)
        .getByRole("button", { name: "Approve" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  it("closes when someone else decided the client first", async () => {
    mocks.approve.mockRejectedValue(serviceError(409, "conflict"));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      await within(dialog).findByRole("radio", { name: /Example CLI/ }),
    );
    const approve = within(dialog).getByRole("button", { name: "Approve" });
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));
    mocks.get.mockResolvedValue(
      aCandidate({ status: "dismissed", reason: "noise" }),
    );
    fireEvent.click(approve);

    expect(
      await screen.findByText("This client was already decided."),
    ).toBeTruthy();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("approves again from the product's new revision after it changed", async () => {
    mocks.approve
      .mockRejectedValueOnce(serviceError(409, "conflict"))
      .mockResolvedValueOnce(aCandidate({ status: "approved" }));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      await within(dialog).findByRole("radio", { name: /Example CLI/ }),
    );
    const approve = within(dialog).getByRole("button", { name: "Approve" });
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));
    mocks.getProduct.mockResolvedValue(
      aProductDetail({ revision: "2026-03-01T00:00:00.5Z" }),
    );
    fireEvent.click(approve);

    expect(await within(dialog).findByRole("alert")).toBeTruthy();
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));
    await waitFor(() => expect(mocks.getProduct).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));
    fireEvent.click(approve);

    expect(await screen.findByText("Client approved.")).toBeTruthy();
    expect(mocks.approve).toHaveBeenLastCalledWith({
      id: ID,
      productId: "example-cli",
      revision: "2026-03-01T00:00:00.5Z",
    });
  });

  it("says when products fail to load or none match", async () => {
    mocks.listProducts.mockRejectedValueOnce(new Error("boom"));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    expect((await within(dialog).findByRole("alert")).textContent).toContain(
      "Could not load AI products.",
    );

    mocks.listProducts.mockResolvedValue({ products: [], truncated: false });
    fireEvent.change(within(dialog).getByLabelText("Search AI products"), {
      target: { value: "nothing" },
    });
    expect(
      await within(dialog).findByText("No AI product matches."),
    ).toBeTruthy();
    expect(
      within(dialog)
        .getByRole("button", { name: "Approve" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  it("drops a chosen product the list no longer shows or the mode leaves", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      await within(dialog).findByRole("radio", { name: /Example CLI/ }),
    );
    const approve = within(dialog).getByRole("button", { name: "Approve" });
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));

    fireEvent.click(
      within(dialog).getByRole("radio", { name: "New AI product" }),
    );
    fireEvent.click(
      within(dialog).getByRole("radio", { name: "Existing AI product" }),
    );
    const product = await within(dialog).findByRole("radio", {
      name: /Example CLI/,
    });
    expect((product as HTMLInputElement).checked).toBe(false);
    expect(approve.hasAttribute("disabled")).toBe(true);

    fireEvent.click(product);
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));
    mocks.listProducts.mockResolvedValue({ products: [], truncated: false });
    fireEvent.change(within(dialog).getByLabelText("Search AI products"), {
      target: { value: "other" },
    });
    expect(
      await within(dialog).findByText("No AI product matches."),
    ).toBeTruthy();
    expect(approve.hasAttribute("disabled")).toBe(true);
    expect(
      within(dialog).getByText(
        /Choose the AI product to add this CIMD URL to\./,
      ),
    ).toBeTruthy();
  });

  it("keeps the dialog open with the reason when the live check refuses", async () => {
    mocks.approve.mockRejectedValue(
      new ServiceError(
        {
          name: "invalid",
          id: "abc123",
          message:
            "The live check of the CIMD failed, so the client was not approved. The document endpoint returned HTTP 404. It must return 200 without redirecting.",
          fault: false,
          temporary: false,
          timeout: false,
        },
        {
          response: new Response("{}", {
            status: 422,
            headers: { "content-type": "application/json" },
          }),
          request: new Request("https://admin.example.test/"),
          body: "{}",
        },
      ),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    fireEvent.click(screen.getByRole("button", { name: "Approve" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(
      await within(dialog).findByRole("radio", { name: /Example CLI/ }),
    );
    const approve = within(dialog).getByRole("button", { name: "Approve" });
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));
    fireEvent.click(approve);

    const alert = await within(dialog).findByRole("alert");
    expect(alert.textContent).toContain("Could not approve.");
    expect(alert.textContent).toContain("returned HTTP 404");
    expect(screen.getByRole("dialog")).toBeTruthy();
    // A long unbroken product name in a refusal wraps.
    expect(alert.className).toContain("[overflow-wrap:anywhere]");
  });

  it("returns focus to Approve when the dialog is cancelled", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });
    await screen.findByRole("heading", { name: "Example Agent", level: 1 });

    const opener = screen.getByRole("button", { name: "Approve" });
    opener.focus();
    fireEvent.click(opener);
    const dialog = await screen.findByRole("dialog");
    expect(dialog.className).toContain("max-h-[85dvh]");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(document.activeElement).toBe(opener);
    expect(mocks.approve).not.toHaveBeenCalled();
  });

  it("shows a decided client read-only", async () => {
    mocks.get.mockResolvedValue(
      aCandidate({
        status: "approved",
        reviewedAt: new Date("2026-11-02T00:00:00Z"),
      }),
    );
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });

    expect((await screen.findAllByText("Approved")).length).toBeGreaterThan(0);
    expect(screen.getByRole("heading", { name: "Decision" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Dismiss" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Mark customer-specific" }),
    ).toBeNull();
  });

  it("says when no candidate has the ID", async () => {
    mocks.get.mockRejectedValue(serviceError(404, "not_found"));
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/review/${ID}`,
    });

    expect(
      await screen.findByText(
        "No client in the client review queue has this ID.",
      ),
    ).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Back to the client review queue" }),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });
});
