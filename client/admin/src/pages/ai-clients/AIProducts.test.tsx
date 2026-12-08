import { QueryClient } from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AdminAIProduct } from "@gram/admin-client/models/components/adminaiproduct";
import { GramError } from "@gram/admin-client/models/errors/gramerror";
import { ServiceError } from "@gram/admin-client/models/errors/serviceerror";

import { routeTree } from "@/routeTree.gen";
import { renderRouteTree } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  getSession: vi.fn(),
  list: vi.fn(),
  get: vi.fn(),
}));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return { ...actual, getSession: mocks.getSession };
});
vi.mock("@gram/admin-client/react-query/adminListAIProducts.core", () => ({
  buildAdminListAIProductsQuery: (_client: unknown, request: unknown) => ({
    queryKey: ["@gram/admin-client", "admin", "listAIProducts", request],
    queryFn: () => mocks.list(request),
  }),
}));
vi.mock("@gram/admin-client/react-query/adminGetAIProduct.core", () => ({
  buildAdminGetAIProductQuery: (_client: unknown, request: { id: string }) => ({
    queryKey: ["@gram/admin-client", "admin", "getAIProduct", request],
    queryFn: () => mocks.get(request.id),
  }),
}));

// Invented values only: this repository is public.
function aProduct(overrides: Partial<AdminAIProduct> = {}): AdminAIProduct {
  return {
    id: "example-cli",
    displayName: "Example CLI",
    category: "harness",
    vendorKey: "example",
    bundleIds: ["com.example.cli"],
    binaries: ["example"],
    configDirs: ["~/.example"],
    processNames: [],
    clientInfoNames: ["example-cli"],
    deleted: false,
    revision: "2026-02-01T00:00:00.123456Z",
    createdAt: new Date("2026-01-15T00:00:00Z"),
    updatedAt: new Date("2026-02-01T00:00:00Z"),
    blockedOrganizationCount: 3,
    documents: [
      {
        id: "11111111-1111-4111-8111-111111111111",
        url: "https://example.test/*/client.json",
        displayName: "Example connectors",
        enabled: false,
        isPattern: true,
        deleted: false,
        createdAt: new Date("2026-01-15T00:00:00Z"),
        updatedAt: new Date("2026-01-15T00:00:00Z"),
      },
      {
        id: "22222222-2222-4222-8222-222222222222",
        url: "https://example.test/client.json",
        displayName: "Example CLI",
        enabled: true,
        isPattern: false,
        deleted: false,
        verificationError: "jwks_invalid",
        createdAt: new Date("2026-01-15T00:00:00Z"),
        updatedAt: new Date("2026-01-15T00:00:00Z"),
      },
    ],
    ...overrides,
  };
}

// Written out rather than imported, so a changed debounce fails these tests.
const DEBOUNCE_MS = 200;

const CATALOG = [
  {
    id: "example-cli",
    displayName: "Example CLI",
    category: "harness",
    vendorKey: "example",
    documentCount: 2,
    deleted: false,
    updatedAt: new Date("2026-02-01T00:00:00Z"),
  },
  {
    id: "old-tool",
    displayName: "Old Tool",
    vendorKey: "old",
    documentCount: 0,
    deleted: true,
    updatedAt: new Date("2026-02-01T00:00:00Z"),
  },
];

beforeEach(() => {
  for (const mock of Object.values(mocks)) mock.mockReset();
  mocks.getSession.mockResolvedValue({
    email: "ops@example.test",
    name: "Ops",
  });
  // Answers the way the server does: deleted rows only when asked for, and
  // only rows whose name or id holds the search text.
  mocks.list.mockImplementation(
    async ({
      query,
      includeDeleted,
    }: {
      query?: string;
      includeDeleted: boolean;
    }) => ({
      products: CATALOG.filter(
        (product) =>
          (includeDeleted || !product.deleted) &&
          (!query ||
            [product.displayName, product.id].some((field) =>
              field.toLowerCase().includes(query.toLowerCase()),
            )),
      ),
      truncated: false,
    }),
  );
  mocks.get.mockResolvedValue(aProduct());
});

afterEach(() => {
  cleanup();
});

describe("AIProductList", () => {
  it("lists products and keeps default filters out of the address", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients",
    });

    expect(await screen.findByText("Example CLI")).toBeTruthy();
    expect(router.state.location.pathname).toBe("/ai-clients/products");
    expect(router.state.location.searchStr).toBe("");
    expect(mocks.list).toHaveBeenCalledWith({
      query: undefined,
      includeDeleted: false,
    });
    expect(screen.getByText("Coding agent")).toBeTruthy();
    expect(screen.queryByText("Old Tool")).toBeNull();
    expect(screen.queryByText("Deleted")).toBeNull();
    expect(
      screen.getByRole("link", { name: "Example CLI" }).getAttribute("href"),
    ).toBe("/ai-clients/products/example-cli");

    fireEvent.click(screen.getByRole("switch"));
    expect(await screen.findByText("Old Tool")).toBeTruthy();
    expect(screen.getByText("Deleted")).toBeTruthy();
    expect(screen.getByText("None (MCP sign-in only)")).toBeTruthy();
    expect(mocks.list).toHaveBeenLastCalledWith({
      query: undefined,
      includeDeleted: true,
    });

    fireEvent.change(screen.getByLabelText("Search AI products"), {
      target: { value: "exa" },
    });
    await waitFor(() =>
      expect(mocks.list).toHaveBeenLastCalledWith({
        query: "exa",
        includeDeleted: true,
      }),
    );
    await waitFor(() => expect(screen.queryByText("Old Tool")).toBeNull());
    expect(router.state.location.search).toEqual({ q: "exa", deleted: true });
  });

  it("requests the list once a burst of typing settles", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products",
    });
    await screen.findByText("Example CLI");
    const box = screen.getByLabelText("Search AI products") as HTMLInputElement;
    const requested = () =>
      mocks.list.mock.calls.map(([request]) => request.query);

    vi.useFakeTimers();
    try {
      const tick = (ms: number) =>
        act(async () => {
          vi.advanceTimersByTime(ms);
        });
      for (const value of ["e", "ex", "exa"]) {
        fireEvent.change(box, { target: { value } });
        await tick(DEBOUNCE_MS - 1);
      }
      expect(box.value).toBe("exa");
      expect(router.state.location.search).toEqual({ q: "exa" });
      expect(screen.getByRole("status").textContent).toBe("Updating results…");
      expect(screen.getByText("Example CLI")).toBeTruthy();
      expect(requested()).toEqual([undefined]);

      await tick(1);
      expect(requested()).toEqual([undefined, "exa"]);
      await tick(DEBOUNCE_MS * 2);
      expect(requested()).toEqual([undefined, "exa"]);
    } finally {
      vi.useRealTimers();
    }
    await waitFor(() =>
      expect(screen.getByRole("status").textContent).toBe(""),
    );
  });

  it("says so when nothing matches and offers to clear the search", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products?q=zzz",
    });

    expect(
      await screen.findByText("No AI products match your search."),
    ).toBeTruthy();
    const box = screen.getByLabelText("Search AI products") as HTMLInputElement;
    expect(box.value).toBe("zzz");

    fireEvent.click(screen.getByRole("button", { name: "Clear search" }));

    expect(await screen.findByText("Example CLI")).toBeTruthy();
    expect(router.state.location.search).toEqual({});
    expect(box.value).toBe("");
  });

  it("says when the database holds no products", async () => {
    mocks.list.mockResolvedValue({ products: [], truncated: false });
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products?deleted=true",
    });

    expect(
      await screen.findByText("No AI products are saved in the catalog."),
    ).toBeTruthy();
  });

  it("points to deleted products when no active one exists", async () => {
    mocks.list.mockResolvedValue({ products: [], truncated: false });
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/products" });

    expect(
      await screen.findByText(
        "No active AI products. Turn on Show deleted AI products to see removed ones.",
      ),
    ).toBeTruthy();
  });

  it("restores the search box when history steps back", async () => {
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products",
    });
    await screen.findByText("Example CLI");
    const box = () =>
      screen.getByLabelText("Search AI products") as HTMLInputElement;

    fireEvent.change(box(), { target: { value: "exa" } });
    await waitFor(() =>
      expect(router.state.location.search).toEqual({ q: "exa" }),
    );

    await act(() => router.navigate({ to: "/ai-clients/products" }));
    await waitFor(() => expect(box().value).toBe(""));

    await act(async () => {
      router.history.back();
    });
    await waitFor(() =>
      expect(router.state.location.search).toEqual({ q: "exa" }),
    );
    await waitFor(() => expect(box().value).toBe("exa"));
  });

  it("does not call an empty earlier result a no-match while the next loads", async () => {
    mocks.list.mockResolvedValue({ products: [], truncated: false });
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products?q=zzz",
    });
    await screen.findByText("No AI products match your search.");
    mocks.list.mockReturnValue(new Promise(() => {}));

    fireEvent.click(screen.getByRole("switch"));

    await waitFor(() =>
      expect(
        screen.queryByText("No AI products match your search."),
      ).toBeNull(),
    );
    expect(screen.queryByRole("button", { name: "Clear search" })).toBeNull();
  });

  it("dims stale rows and makes them inert while new filters load", async () => {
    const { container } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products",
    });
    await screen.findByText("Example CLI");
    mocks.list.mockReturnValue(new Promise(() => {}));

    fireEvent.click(screen.getByRole("switch"));

    await waitFor(() =>
      expect(container.querySelector('[aria-busy="true"]')).not.toBeNull(),
    );
    const table = container.querySelector('[aria-busy="true"]');
    expect(table?.hasAttribute("inert")).toBe(true);
    expect(table?.textContent).toContain("Example CLI");
    expect(screen.getByRole("status").textContent).toBe("Updating results…");
  });

  it("caps search text from the address at the API limit", async () => {
    await renderRouteTree(routeTree, {
      initialPath: `/ai-clients/products?q=${"a".repeat(300)}`,
    });

    await waitFor(() =>
      expect(mocks.list).toHaveBeenCalledWith({
        query: "a".repeat(256),
        includeDeleted: false,
      }),
    );
  });

  it("caps typed search text by characters, not UTF-16 units", async () => {
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/products" });
    const box = screen.getByLabelText("Search AI products") as HTMLInputElement;
    expect(box.maxLength).toBe(-1);

    fireEvent.change(box, { target: { value: "\u{1F600}".repeat(300) } });
    await waitFor(() =>
      expect(mocks.list).toHaveBeenLastCalledWith({
        query: "\u{1F600}".repeat(256),
        includeDeleted: false,
      }),
    );
  });

  it("says when the list is cut short", async () => {
    mocks.list.mockResolvedValue({
      products: [
        {
          id: "example-cli",
          displayName: "Example CLI",
          vendorKey: "example",
          documentCount: 0,
          deleted: false,
          updatedAt: new Date("2026-02-01T00:00:00Z"),
        },
      ],
      truncated: true,
    });
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/products" });

    expect(
      await screen.findByText(
        "Only the first 1 AI products are shown. Search to find the rest.",
      ),
    ).toBeTruthy();
  });

  it("offers a retry inside the table when the list fails", async () => {
    mocks.list.mockRejectedValue(new Error("boom"));
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/products" });

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Couldn't load AI products.");
    expect(alert.closest("td")).not.toBeNull();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("keeps the rows it has when a refresh fails", async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products",
      queryClient,
    });
    await screen.findByText("Example CLI");
    mocks.list.mockRejectedValue(new Error("boom"));

    await act(() => queryClient.refetchQueries());

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Couldn't refresh AI products.");
    expect(screen.getByRole("link", { name: "Example CLI" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it.each([
    [
      "a first load",
      "/ai-clients/products?q=zzz",
      "Couldn't load AI products.",
    ],
    ["a refresh", "/ai-clients/products", "Couldn't refresh AI products."],
  ])(
    "hides the error from %s while an edited search settles",
    async (_, initialPath, message) => {
      const queryClient = new QueryClient({
        defaultOptions: { queries: { retry: false } },
      });
      const answer = mocks.list.getMockImplementation()!;
      const firstLoad = initialPath.includes("q=");
      let failing = firstLoad;
      mocks.list.mockImplementation((request: { query?: string }) =>
        failing && request.query !== "exa"
          ? Promise.reject(new Error("boom"))
          : answer(request),
      );
      await renderRouteTree(routeTree, { initialPath, queryClient });
      if (!failing) {
        await screen.findByText("Example CLI");
        failing = true;
        await act(() => queryClient.refetchQueries());
      }
      expect((await screen.findByRole("alert")).textContent).toContain(message);
      const box = screen.getByLabelText(
        "Search AI products",
      ) as HTMLInputElement;
      const requested = () =>
        mocks.list.mock.calls.map(([request]) => request.query);
      const before = requested();

      vi.useFakeTimers();
      try {
        const tick = (ms: number) =>
          act(async () => {
            vi.advanceTimersByTime(ms);
          });
        fireEvent.change(box, { target: { value: "exa" } });
        expect(screen.queryByRole("alert")).toBeNull();
        expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
        expect(screen.getByRole("status").textContent).toBe(
          "Updating results…",
        );
        expect(screen.getAllByText("Updating results…")).toHaveLength(
          firstLoad ? 2 : 1,
        );
        expect(requested()).toEqual(before);

        await tick(DEBOUNCE_MS);
        expect(requested()).toEqual([...before, "exa"]);
        await tick(DEBOUNCE_MS * 2);
        expect(requested()).toEqual([...before, "exa"]);
      } finally {
        vi.useRealTimers();
      }
      expect(await screen.findByText("Example CLI")).toBeTruthy();
      expect(screen.queryByRole("alert")).toBeNull();
    },
  );
});

describe("AIProductDetail", () => {
  it("shows signatures, documents and the block count", async () => {
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products/example-cli",
    });

    expect(
      await screen.findByRole("heading", { name: "Example CLI", level: 1 }),
    ).toBeTruthy();
    expect(mocks.get).toHaveBeenCalledWith("example-cli");
    expect(screen.getByText("com.example.cli")).toBeTruthy();
    expect(screen.getByText("~/.example")).toBeTruthy();
    expect(screen.getByText("3")).toBeTruthy();
    expect(screen.getByText("URL pattern")).toBeTruthy();
    expect(screen.getByText("Exact URL")).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Copy CIMD URL of Example CLI" }),
    ).toBeTruthy();
    expect(screen.getByText("Off")).toBeTruthy();
    expect(screen.getByText("On")).toBeTruthy();
    expect(screen.getByText("Check failed")).toBeTruthy();
    expect(screen.getByText("jwks is not a valid JWK Set")).toBeTruthy();
    expect(screen.getByText("Error code")).toBeTruthy();
    expect(screen.getByText("jwks_invalid")).toBeTruthy();
    expect(screen.getByText("Organizations with a saved block")).toBeTruthy();
    expect(screen.getAllByText("Added by the built-in list")).toHaveLength(3);
    expect(screen.getByText("Not checked")).toBeTruthy();
    expect(screen.getAllByText("Feb 1, 2026, 12:00 AM UTC")[0]?.tagName).toBe(
      "TIME",
    );
  });

  it("puts sign-in documents right after the overview", async () => {
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products/example-cli",
    });
    await screen.findByRole("heading", { name: "Example CLI", level: 1 });

    expect(
      screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent),
    ).toEqual([
      "Overview",
      "Client ID metadata documents (CIMD)",
      "Device signatures",
      "Reported names (MCP clientInfo.name)",
    ]);
  });

  it("shows an unknown check failure once, with its code", async () => {
    mocks.get.mockResolvedValue(
      aProduct({
        documents: [
          {
            id: "33333333-3333-4333-8333-333333333333",
            url: "https://example.test/new.json",
            displayName: "New document",
            enabled: true,
            isPattern: false,
            deleted: false,
            verificationError: "something_new",
            createdAt: new Date("2026-01-15T00:00:00Z"),
            updatedAt: new Date("2026-01-15T00:00:00Z"),
          },
        ],
      }),
    );
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products/example-cli",
    });

    expect(await screen.findAllByText("Check failed")).toHaveLength(1);
    expect(screen.getByText("something_new")).toBeTruthy();
  });

  it("shows a zero block count as a number", async () => {
    mocks.get.mockResolvedValue(aProduct({ blockedOrganizationCount: 0 }));
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products/example-cli",
    });

    const label = await screen.findByText("Organizations with a saved block");
    expect(label.nextElementSibling?.textContent).toBe("0");
  });

  it("calls On the saved setting when the AI product is deleted", async () => {
    mocks.get.mockResolvedValue(aProduct({ deleted: true }));
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products/example-cli",
    });

    expect(await screen.findByText("On", { exact: true })).toBeTruthy();
    fireEvent.click(screen.getByText("About status and checks"));
    expect(
      screen.getByText(
        /Status is the saved setting\..*CIMDs on deleted AI products are inactive at MCP sign-in/,
      ),
    ).toBeTruthy();
  });

  it("names staff authors and explains blocks on a deleted product", async () => {
    mocks.get.mockResolvedValue(
      aProduct({
        deleted: true,
        createdBy: "user:staff-a",
        updatedBy: "user:staff-b",
      }),
    );
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products/example-cli",
    });

    expect(
      await screen.findByText(
        "This AI product is deleted. Servers no longer recognize it on devices or at MCP sign-in. Organizations' saved blocks on it are kept. A block stops applying to a client_id that another AI product's CIMD then matches. Its CIMDs keep their saved status but are inactive at MCP sign-in. Restore it to change it again.",
      ),
    ).toBeTruthy();
    expect(screen.getByText("Organizations with a saved block")).toBeTruthy();
    expect(
      screen.getByText(
        "Deleting this AI product does not remove saved blocks.",
      ),
    ).toBeTruthy();
    expect(screen.getByText("Added by Staff ID user:staff-a")).toBeTruthy();
    expect(screen.getByText("Changed by Staff ID user:staff-b")).toBeTruthy();
  });

  it("says when no product has the ID", async () => {
    mocks.get.mockRejectedValue(
      new ServiceError(
        {
          name: "not_found",
          id: "abc123",
          message: "product not found",
          fault: false,
          temporary: false,
          timeout: false,
        },
        {
          response: new Response("{}", {
            status: 404,
            headers: { "content-type": "application/json" },
          }),
          request: new Request("https://admin.example.test/"),
          body: "{}",
        },
      ),
    );
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products/missing",
    });

    expect(await screen.findByText("No AI product has this ID.")).toBeTruthy();
    expect(
      screen.getByRole("link", { name: "Back to AI products" }),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });

  it("treats a 404 that is not the server's answer as a failure", async () => {
    mocks.get.mockRejectedValue(
      new GramError("Not Found", {
        response: new Response("<html>Not Found</html>", {
          status: 404,
          headers: { "content-type": "text/html" },
        }),
        request: new Request("https://admin.example.test/"),
        body: "<html>Not Found</html>",
      }),
    );
    await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products/missing",
    });

    expect(
      await screen.findByText(/Could not load this AI product/),
    ).toBeTruthy();
    expect(screen.queryByText("No AI product has this ID.")).toBeNull();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });
});
