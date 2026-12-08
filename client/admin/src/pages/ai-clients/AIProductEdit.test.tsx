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
import { ServiceError } from "@gram/admin-client/models/errors/serviceerror";

import { routeTree } from "@/routeTree.gen";
import { renderRouteTree } from "@/test/harness";

import { lines } from "./aiProductLabels";

const mocks = vi.hoisted(() => ({
  getSession: vi.fn(),
  list: vi.fn(),
  get: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  remove: vi.fn(),
  restore: vi.fn(),
  addDocument: vi.fn(),
  setEnabled: vi.fn(),
  removeDocument: vi.fn(),
  reverify: vi.fn(),
  listCandidates: vi.fn(),
  getCandidate: vi.fn(),
  approve: vi.fn(),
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
      queryFn: () => mocks.listCandidates(request),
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
      queryFn: () => mocks.getCandidate(request.id),
    }),
  }),
);
vi.mock("@gram/admin-client/react-query/adminGetAIProduct.core", () => ({
  buildAdminGetAIProductQuery: (_client: unknown, request: { id: string }) => ({
    queryKey: ["@gram/admin-client", "admin", "getAIProduct", request],
    queryFn: () => mocks.get(request.id),
  }),
}));

// The SDK functions answer with a result object rather than throwing.
async function result(call: () => Promise<unknown>) {
  try {
    return { ok: true, value: await call() };
  } catch (error) {
    return { ok: false, error };
  }
}
vi.mock("@gram/admin-client/funcs/adminCreateAIProduct", () => ({
  adminCreateAIProduct: (_c: unknown, request: unknown) =>
    result(() => mocks.create(request)),
}));
vi.mock("@gram/admin-client/funcs/adminUpdateAIProduct", () => ({
  adminUpdateAIProduct: (_c: unknown, request: unknown) =>
    result(() => mocks.update(request)),
}));
vi.mock("@gram/admin-client/funcs/adminDeleteAIProduct", () => ({
  adminDeleteAIProduct: (_c: unknown, request: unknown) =>
    result(() => mocks.remove(request)),
}));
vi.mock("@gram/admin-client/funcs/adminRestoreAIProduct", () => ({
  adminRestoreAIProduct: (_c: unknown, request: unknown) =>
    result(() => mocks.restore(request)),
}));
vi.mock("@gram/admin-client/funcs/adminCreateAIProductDocument", () => ({
  adminCreateAIProductDocument: (_c: unknown, request: unknown) =>
    result(() => mocks.addDocument(request)),
}));
vi.mock("@gram/admin-client/funcs/adminSetAIProductDocumentEnabled", () => ({
  adminSetAIProductDocumentEnabled: (_c: unknown, request: unknown) =>
    result(() => mocks.setEnabled(request)),
}));
vi.mock("@gram/admin-client/funcs/adminDeleteAIProductDocument", () => ({
  adminDeleteAIProductDocument: (_c: unknown, request: unknown) =>
    result(() => mocks.removeDocument(request)),
}));
vi.mock("@gram/admin-client/funcs/adminApproveCIMDClientCandidate", () => ({
  adminApproveCIMDClientCandidate: (_c: unknown, request: unknown) =>
    result(() => mocks.approve(request)),
}));
vi.mock("@gram/admin-client/funcs/adminReverifyAIProductDocument", () => ({
  adminReverifyAIProductDocument: (_c: unknown, request: unknown) =>
    result(() => mocks.reverify(request)),
}));

const PATTERN_ID = "11111111-1111-4111-8111-111111111111";
const EXACT_ID = "22222222-2222-4222-8222-222222222222";

// Invented values only: this repository is public.
function aProduct(overrides: Partial<AdminAIProduct> = {}): AdminAIProduct {
  return {
    id: "example-cli",
    displayName: "Example CLI",
    category: "harness",
    vendorKey: "example",
    bundleIds: [],
    binaries: ["example"],
    configDirs: ["~/.example"],
    processNames: [],
    clientInfoNames: ["example-cli"],
    deleted: false,
    createdAt: new Date("2026-01-15T00:00:00Z"),
    updatedAt: new Date("2026-02-01T00:00:00Z"),
    revision: "2026-02-01T00:00:00.123456Z",
    blockedOrganizationCount: 3,
    documents: [
      {
        id: PATTERN_ID,
        url: "https://example.test/*/client.json",
        displayName: "Example connectors",
        enabled: false,
        isPattern: true,
        deleted: false,
        createdAt: new Date("2026-01-15T00:00:00Z"),
        updatedAt: new Date("2026-01-15T00:00:00Z"),
      },
      {
        id: EXACT_ID,
        url: "https://example.test/client.json",
        displayName: "Example sign-in",
        enabled: true,
        isPattern: false,
        deleted: false,
        createdAt: new Date("2026-01-15T00:00:00Z"),
        updatedAt: new Date("2026-01-15T00:00:00Z"),
      },
    ],
    ...overrides,
  };
}

function serviceError(status: number, name: string, message: string) {
  return new ServiceError(
    {
      name,
      id: "abc123",
      message,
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

function field(dialog: HTMLElement, label: string): HTMLElement {
  return within(dialog).getByLabelText(label);
}

function type(dialog: HTMLElement, label: string, value: string): void {
  fireEvent.change(field(dialog, label), { target: { value } });
}

async function openProductPage() {
  const rendered = await renderRouteTree(routeTree, {
    initialPath: "/ai-clients/products/example-cli",
  });
  await screen.findByRole("heading", { level: 1, name: "Example CLI" });
  return rendered;
}

beforeEach(() => {
  for (const mock of Object.values(mocks)) mock.mockReset();
  mocks.getSession.mockResolvedValue({
    email: "ops@example.test",
    name: "Ops",
  });
  mocks.list.mockResolvedValue({ products: [], truncated: false });
  mocks.get.mockResolvedValue(aProduct());
  mocks.listCandidates.mockResolvedValue({ candidates: [], truncated: false });
});

afterEach(() => {
  cleanup();
});

describe("lines", () => {
  it("keeps one trimmed entry per non-blank line", () => {
    expect(lines(" a \n\n b\r\n  ")).toEqual(["a", "b"]);
  });
});

describe("New product", () => {
  it("fills the ID from the name until staff type their own", async () => {
    mocks.create.mockImplementation(async () =>
      aProduct({
        id: "demo-agent-2",
        displayName: "Demo Agent",
        documents: [],
      }),
    );
    mocks.get.mockResolvedValue(
      aProduct({
        id: "demo-agent-2",
        displayName: "Demo Agent",
        documents: [],
      }),
    );
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/products" });
    fireEvent.click(
      await screen.findByRole("button", { name: "New AI product" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "New AI product",
    });
    const id = field(dialog, "ID") as HTMLInputElement;

    type(dialog, "Name", "Demo Agent!");
    expect(id.value).toBe("demo-agent");
    type(dialog, "Name", "!!!");
    expect(id.value).toBe("");
    type(dialog, "Name", "Demo Agent");
    expect(id.value).toBe("demo-agent");

    type(dialog, "ID", "demo-agent-2");
    type(dialog, "Name", "Demo Agent Two");
    expect(id.value).toBe("demo-agent-2");

    type(dialog, "Vendor key", "democo");
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Add AI product" }),
    );
    await waitFor(() =>
      expect(mocks.create).toHaveBeenCalledWith(
        expect.objectContaining({ id: "demo-agent-2", vendorKey: "democo" }),
      ),
    );
  });

  it("follows the name again after the ID is cleared", async () => {
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/products" });
    fireEvent.click(
      await screen.findByRole("button", { name: "New AI product" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "New AI product",
    });
    const id = field(dialog, "ID") as HTMLInputElement;
    type(dialog, "ID", "custom-id");
    type(dialog, "Name", "Demo Agent");
    expect(id.value).toBe("custom-id");
    type(dialog, "ID", "");
    type(dialog, "Name", "Demo Agent Three");
    expect(id.value).toBe("demo-agent-three");
  });

  it("adds a product and opens its page", async () => {
    mocks.create.mockImplementation(async () =>
      aProduct({ id: "new-tool", displayName: "New Tool", documents: [] }),
    );
    mocks.get.mockResolvedValue(
      aProduct({ id: "new-tool", displayName: "New Tool", documents: [] }),
    );
    const { router } = await renderRouteTree(routeTree, {
      initialPath: "/ai-clients/products",
    });
    fireEvent.click(
      await screen.findByRole("button", { name: "New AI product" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "New AI product",
    });
    const save = within(dialog).getByRole("button", { name: "Add AI product" });
    expect(save.hasAttribute("disabled")).toBe(true);

    type(dialog, "Name", " New Tool ");
    type(dialog, "ID", "new-tool");
    type(dialog, "Vendor key", "newco");
    expect(within(dialog).queryByRole("note")).toBeNull();
    fireEvent.click(within(dialog).getByLabelText("Coding agent (harness)"));
    type(dialog, "Binary names (on PATH)", "newtool\n\n  newtool-beta ");
    expect(within(dialog).getByRole("note").textContent).toBe(
      "Changes to device signatures reach every organization's devices on their next check-in.",
    );
    type(
      dialog,
      "Reported names (MCP clientInfo.name, one per line)",
      "New Tool",
    );
    fireEvent.click(save);

    await waitFor(() =>
      expect(router.state.location.pathname).toBe(
        "/ai-clients/products/new-tool",
      ),
    );
    expect(mocks.create).toHaveBeenCalledWith({
      id: "new-tool",
      vendorKey: "newco",
      displayName: "New Tool",
      category: "harness",
      bundleIds: [],
      binaries: ["newtool", "newtool-beta"],
      configDirs: [],
      processNames: [],
      versionPlistKey: undefined,
      clientInfoNames: ["New Tool"],
    });
    expect(
      await screen.findByRole("heading", { level: 1, name: "New Tool" }),
    ).toBeTruthy();
  });

  it("keeps the form and shows why a save was refused", async () => {
    mocks.create.mockRejectedValue(
      serviceError(
        409,
        "conflict",
        'An AI product with the ID "new-tool" already exists.',
      ),
    );
    await renderRouteTree(routeTree, { initialPath: "/ai-clients/products" });
    const opener = await screen.findByRole("button", {
      name: "New AI product",
    });
    fireEvent.click(opener);
    const dialog = await screen.findByRole("dialog", {
      name: "New AI product",
    });
    type(dialog, "Name", "New Tool");
    type(dialog, "ID", "new-tool");
    type(dialog, "Vendor key", "newco");
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Add AI product" }),
    );

    expect((await within(dialog).findByRole("alert")).textContent).toContain(
      'An AI product with the ID "new-tool" already exists.',
    );
    expect((field(dialog, "ID") as HTMLInputElement).value).toBe("new-tool");

    fireEvent.keyDown(dialog, { key: "Escape" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(opener));
  });
});

describe("Product page", () => {
  it("edits a product from the revision the form opened with", async () => {
    mocks.update.mockImplementation(async () =>
      aProduct({ displayName: "Example CLI 2", revision: "r2" }),
    );
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    expect(within(dialog).queryByLabelText("ID")).toBeNull();
    expect(within(dialog).queryByLabelText("Vendor")).toBeNull();
    expect(
      (field(dialog, "Binary names (on PATH)") as HTMLTextAreaElement).value,
    ).toBe("example");

    type(dialog, "Name", "Example CLI 2");
    expect(within(dialog).queryByRole("note")).toBeNull();
    type(dialog, "Process names", "example-proc");
    expect(within(dialog).getByRole("note")).toBeTruthy();
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );

    expect((await screen.findByRole("status")).textContent).toBe(
      "Changes saved.",
    );
    expect(mocks.update).toHaveBeenCalledWith({
      id: "example-cli",
      revision: "2026-02-01T00:00:00.123456Z",
      displayName: "Example CLI 2",
      category: "harness",
      bundleIds: [],
      binaries: ["example"],
      configDirs: ["~/.example"],
      processNames: ["example-proc"],
      versionPlistKey: undefined,
      clientInfoNames: ["example-cli"],
    });
    expect(
      screen.getByRole("heading", { level: 1, name: "Example CLI 2" }),
    ).toBeTruthy();
    await waitFor(() =>
      expect(document.activeElement).toBe(
        screen.getByRole("button", { name: "Edit" }),
      ),
    );
  });

  it("shows a refused edit in the form", async () => {
    mocks.update.mockRejectedValue(
      serviceError(
        409,
        "conflict",
        "Someone changed this AI product after you opened it. Reload the page and try again.",
      ),
    );
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    expect((await within(dialog).findByRole("alert")).textContent).toContain(
      "Someone changed this AI product after you opened it.",
    );
    expect(screen.getByRole("dialog")).toBeTruthy();
  });

  it("keeps the draft when the reread after a refused edit fails", async () => {
    mocks.update.mockRejectedValue(
      serviceError(
        409,
        "conflict",
        "Someone changed this AI product after you opened it.",
      ),
    );
    await openProductPage();
    mocks.get.mockRejectedValue(new Error("network down"));
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    type(dialog, "Name", "My draft");
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );

    await waitFor(() =>
      expect(
        within(dialog)
          .getAllByRole("alert")
          .map((alert) => alert.textContent)
          .join(" "),
      ).toContain("Could not load the latest version. network down"),
    );
    expect(screen.getByRole("dialog")).toBe(dialog);
    expect((field(dialog, "Name") as HTMLInputElement).value).toBe("My draft");

    mocks.get.mockResolvedValue(
      aProduct({ displayName: "Their name", revision: "r2" }),
    );
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    expect((await within(dialog).findByRole("alert")).textContent).toContain(
      "This AI product changed while you were editing.",
    );
    expect((field(dialog, "Name") as HTMLInputElement).value).toBe("My draft");
    expect(
      mocks.update.mock.calls.map(([request]) => request.revision),
    ).toEqual(["2026-02-01T00:00:00.123456Z", "2026-02-01T00:00:00.123456Z"]);
  });

  it("deletes a product, leaving it read-only until it is restored", async () => {
    const deleted = aProduct({ deleted: true });
    mocks.remove.mockResolvedValue(deleted);
    mocks.restore.mockResolvedValue(aProduct());
    await openProductPage();

    const opener = screen.getByRole("button", { name: "Delete" });
    fireEvent.click(opener);
    let dialog = await screen.findByRole("dialog", {
      name: "Delete Example CLI?",
    });
    expect(dialog.textContent).toContain("within about a minute");
    expect(dialog.textContent).toContain(
      "Organizations' saved blocks on it are kept. A block stops applying to a client_id that another AI product's CIMD then matches.",
    );
    expect(dialog.textContent).toContain(
      "3 organizations have a saved block on it.",
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(document.activeElement).toBe(opener));

    fireEvent.click(opener);
    dialog = await screen.findByRole("dialog", { name: "Delete Example CLI?" });
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Delete AI product" }),
    );
    expect((await screen.findByRole("status")).textContent).toBe(
      "AI product deleted.",
    );
    expect(mocks.remove).toHaveBeenCalledWith({ id: "example-cli" });
    // The button that opened the dialog is gone, so focus lands on the heading.
    await waitFor(() =>
      expect(document.activeElement).toBe(
        screen.getByRole("heading", { level: 1, name: "Example CLI" }),
      ),
    );
    expect(screen.queryByRole("button", { name: "Edit" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Add CIMD" })).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Turn on Example connectors" }),
    ).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Restore" }));
    dialog = await screen.findByRole("dialog", {
      name: "Restore Example CLI?",
    });
    expect(dialog.textContent).toContain(
      "reach every organization's devices on their next check-in",
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Restore" }));
    expect((await screen.findByRole("status")).textContent).toBe(
      "AI product restored.",
    );
    expect(mocks.restore).toHaveBeenCalledWith({ id: "example-cli" });
    expect(screen.getByRole("button", { name: "Edit" })).toBeTruthy();
  });

  it("adds a document that stays off unless turned on", async () => {
    mocks.addDocument.mockResolvedValue(aProduct());
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Add CIMD" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Add a CIMD to Example CLI",
    });
    const save = within(dialog).getByRole("button", { name: "Add CIMD" });
    expect(save.hasAttribute("disabled")).toBe(true);
    type(dialog, "CIMD URL", " https://example.test/mcp/*/client.json ");
    fireEvent.click(within(dialog).getByLabelText("URL pattern"));
    type(dialog, "Client name", "Example servers");
    expect(
      within(dialog).getByRole("checkbox").getAttribute("aria-checked"),
    ).toBe("false");
    fireEvent.click(save);

    expect((await screen.findByRole("status")).textContent).toBe("CIMD added.");
    expect(mocks.addDocument).toHaveBeenCalledWith({
      productId: "example-cli",
      url: "https://example.test/mcp/*/client.json",
      isPattern: true,
      displayName: "Example servers",
      enabled: false,
    });
  });

  it("turns documents on and off and deletes them after a confirm", async () => {
    mocks.setEnabled.mockResolvedValue(aProduct());
    mocks.removeDocument.mockResolvedValue(
      aProduct({
        documents: aProduct().documents.map((d) =>
          d.id === EXACT_ID ? { ...d, deleted: true } : d,
        ),
      }),
    );
    await openProductPage();

    fireEvent.click(
      screen.getByRole("button", { name: "Turn on Example connectors" }),
    );
    let dialog = await screen.findByRole("dialog", {
      name: "Turn on Example connectors?",
    });
    expect(dialog.textContent).toContain("https://example.test/*/client.json");
    fireEvent.click(within(dialog).getByRole("button", { name: "Turn on" }));
    expect((await screen.findByRole("status")).textContent).toBe(
      "CIMD turned on.",
    );
    expect(mocks.setEnabled).toHaveBeenCalledWith({
      id: PATTERN_ID,
      enabled: true,
    });

    fireEvent.click(
      screen.getByRole("button", { name: "Turn off Example sign-in" }),
    );
    dialog = await screen.findByRole("dialog", {
      name: "Turn off Example sign-in?",
    });
    expect(dialog.textContent).toContain(
      "An equally specific CIMD that is on can still match the same client_id. A broader URL pattern does not take over.",
    );
    expect(dialog.textContent).toContain(
      "Organizations' saved blocks on the AI product are kept. A block stops applying to a client_id that another AI product's CIMD then matches.",
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(mocks.setEnabled).toHaveBeenCalledTimes(1);

    fireEvent.click(
      screen.getByRole("button", { name: "Delete Example sign-in" }),
    );
    dialog = await screen.findByRole("dialog", {
      name: "Delete Example sign-in?",
    });
    expect(dialog.textContent).toContain(
      "Within about a minute, this CIMD stops matching client_ids. Another CIMD that matches the same client_id, of this or another AI product, then decides it.",
    );
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Delete CIMD" }),
    );
    expect((await screen.findByRole("status")).textContent).toBe(
      "CIMD deleted.",
    );
    expect(mocks.removeDocument).toHaveBeenCalledWith({ id: EXACT_ID });
    expect(
      screen.queryByRole("button", { name: "Delete Example sign-in" }),
    ).toBeNull();
  });

  it("re-verifies an exact document and shows the result", async () => {
    const checkedAt = new Date("2026-03-01T10:00:00Z");
    const withCheck = (error?: string) =>
      aProduct({
        documents: aProduct().documents.map((d) =>
          d.id === EXACT_ID
            ? { ...d, verifiedAt: checkedAt, verificationError: error }
            : d,
        ),
      });
    mocks.reverify.mockResolvedValueOnce({
      product: withCheck("client_id_mismatch"),
      passed: false,
      detail: "client_id in the document does not match the URL.",
    });
    await openProductPage();

    // A URL pattern has no single CIMD URL to fetch.
    expect(
      screen.queryByRole("button", { name: "Check again: Example connectors" }),
    ).toBeNull();
    // The server's reread after the check matches its answer.
    mocks.get.mockResolvedValue(withCheck("client_id_mismatch"));
    fireEvent.click(
      screen.getByRole("button", { name: "Check again: Example sign-in" }),
    );
    expect((await screen.findByRole("status")).textContent).toBe(
      "Check failed. client_id in the document does not match the URL.",
    );
    expect(mocks.reverify).toHaveBeenCalledWith({ id: EXACT_ID });
    expect(screen.getByText("Check failed")).toBeTruthy();
    expect(screen.getByText("CIMD names a different client_id")).toBeTruthy();
    expect(screen.getByText(/Last checked/).textContent).toContain("2026");
    // The check leaves the document on.
    expect(
      screen.getByRole("button", { name: "Turn off Example sign-in" }),
    ).toBeTruthy();

    mocks.get.mockResolvedValue(withCheck());
    mocks.reverify.mockResolvedValueOnce({
      product: withCheck(),
      passed: true,
      detail: "The client ID metadata document is reachable and valid.",
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Check again: Example sign-in" }),
    );
    await waitFor(() =>
      expect(screen.getByRole("status").textContent).toBe(
        "Check passed. The live CIMD is valid.",
      ),
    );
    // Each check rereads the product, so overlapping answers can't leave
    // stale rows.
    await waitFor(() => expect(mocks.get.mock.calls.length).toBeGreaterThan(2));
    expect(screen.getByText("Checked")).toBeTruthy();
  });

  it("keeps focus on Check again while the check runs", async () => {
    let finish: (value: unknown) => void = () => {};
    mocks.reverify.mockReturnValue(
      new Promise((resolve) => {
        finish = resolve;
      }),
    );
    await openProductPage();

    const button = screen.getByRole("button", {
      name: "Check again: Example sign-in",
    });
    button.focus();
    fireEvent.click(button);
    await waitFor(() => expect(button.textContent).toBe("Checking…"));
    expect(button.getAttribute("aria-disabled")).toBe("true");
    expect(document.activeElement).toBe(button);
    fireEvent.click(button);
    expect(mocks.reverify).toHaveBeenCalledTimes(1);

    await act(async () => {
      finish({ product: aProduct(), passed: true, detail: "ok" });
    });
    await waitFor(() => expect(button.textContent).toBe("Check again"));
  });

  it("rereads the product when an older write's answer lands last", async () => {
    const turnedOn = aProduct({
      documents: aProduct().documents.map((d) =>
        d.id === PATTERN_ID ? { ...d, enabled: true } : d,
      ),
    });
    const latest = aProduct({
      documents: turnedOn.documents.map((d) =>
        d.id === EXACT_ID
          ? { ...d, verifiedAt: new Date("2026-03-01T10:00:00Z") }
          : d,
      ),
    });
    let finishCheck: (value: unknown) => void = () => {};
    mocks.reverify.mockReturnValue(
      new Promise((resolve) => {
        finishCheck = resolve;
      }),
    );
    let finishToggle: (product: AdminAIProduct) => void = () => {};
    mocks.setEnabled.mockReturnValue(
      new Promise<AdminAIProduct>((resolve) => {
        finishToggle = resolve;
      }),
    );
    await openProductPage();

    fireEvent.click(
      screen.getByRole("button", { name: "Check again: Example sign-in" }),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Turn on Example connectors" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "Turn on Example connectors?",
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Turn on" }));
    await waitFor(() => expect(mocks.setEnabled).toHaveBeenCalledTimes(1));

    // The check committed last, but its answer lands first.
    mocks.get.mockResolvedValue(latest);
    await act(async () => {
      finishCheck({ product: latest, passed: true, detail: "ok" });
    });
    expect(await screen.findByText("Checked")).toBeTruthy();
    const reads = mocks.get.mock.calls.length;
    await act(async () => {
      finishToggle(turnedOn);
    });

    await waitFor(() =>
      expect(mocks.get.mock.calls.length).toBeGreaterThan(reads),
    );
    expect(await screen.findByText("Checked")).toBeTruthy();
  });

  it("rereads the product when an edit's answer lands after an approval", async () => {
    const CANDIDATE_ID = "0190aaaa-0000-7000-8000-000000000001";
    const candidate = {
      id: CANDIDATE_ID,
      url: "https://approved.example.test/client.json",
      clientName: "Example Agent",
      status: "pending",
      firstSeenAt: new Date("2026-10-01T00:00:00Z"),
      lastSeenAt: new Date("2026-11-01T00:00:00Z"),
      issuerCount: 1,
      organizationCount: 1,
      platformWide: false,
    };
    const turnedOn = aProduct({
      documents: aProduct().documents.map((d) =>
        d.id === PATTERN_ID ? { ...d, enabled: true } : d,
      ),
    });
    const approved = aProduct({
      documents: [
        ...turnedOn.documents,
        {
          id: "33333333-3333-4333-8333-333333333333",
          url: candidate.url,
          displayName: "Approved sign-in",
          enabled: true,
          isPattern: false,
          deleted: false,
          createdAt: new Date("2026-03-01T00:00:00Z"),
          updatedAt: new Date("2026-03-01T00:00:00Z"),
        },
      ],
    });
    mocks.list.mockResolvedValue({
      products: [
        {
          id: "example-cli",
          displayName: "Example CLI",
          vendorKey: "example",
          documentCount: 2,
          deleted: false,
          updatedAt: new Date("2026-02-01T00:00:00Z"),
        },
      ],
      truncated: false,
    });
    mocks.getCandidate.mockResolvedValue({ candidate, sightings: [] });
    mocks.approve.mockResolvedValue({
      candidate: { ...candidate, status: "approved" },
      productId: "example-cli",
      productName: "Example CLI",
      sightings: [],
    });
    let finishToggle: (product: AdminAIProduct) => void = () => {};
    mocks.setEnabled.mockReturnValue(
      new Promise<AdminAIProduct>((resolve) => {
        finishToggle = resolve;
      }),
    );
    const { router } = await openProductPage();

    fireEvent.click(
      screen.getByRole("button", { name: "Turn on Example connectors" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "Turn on Example connectors?",
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Turn on" }));
    await waitFor(() => expect(mocks.setEnabled).toHaveBeenCalledTimes(1));

    // The toggle committed first; an approval lands while its answer is slow.
    await act(() =>
      router.navigate({
        to: "/ai-clients/review/$candidateId",
        params: { candidateId: CANDIDATE_ID },
      }),
    );
    fireEvent.click(await screen.findByRole("button", { name: "Approve" }));
    const approveDialog = await screen.findByRole("dialog");
    fireEvent.click(
      await within(approveDialog).findByRole("radio", { name: /Example CLI/ }),
    );
    const approve = within(approveDialog).getByRole("button", {
      name: "Approve",
    });
    await waitFor(() => expect(approve.hasAttribute("disabled")).toBe(false));
    mocks.get.mockResolvedValue(approved);
    fireEvent.click(approve);
    expect(await screen.findByText("Client approved.")).toBeTruthy();

    await act(() =>
      router.navigate({
        to: "/ai-clients/products/$productId",
        params: { productId: "example-cli" },
      }),
    );
    expect(await screen.findByText("Approved sign-in")).toBeTruthy();
    const reads = mocks.get.mock.calls.length;
    await act(async () => {
      finishToggle(turnedOn);
    });

    await waitFor(() =>
      expect(mocks.get.mock.calls.length).toBeGreaterThan(reads),
    );
    expect(await screen.findByText("Approved sign-in")).toBeTruthy();
  });

  it("says when a re-verify could not run", async () => {
    mocks.reverify.mockRejectedValue(
      serviceError(
        503,
        "unavailable",
        "Live CIMD checks are not available on this server.",
      ),
    );
    await openProductPage();

    fireEvent.click(
      screen.getByRole("button", { name: "Check again: Example sign-in" }),
    );
    expect((await screen.findByRole("status")).textContent).toContain(
      "Could not check the CIMD.",
    );
  });

  it("says how many documents a restore turned off", async () => {
    mocks.get.mockResolvedValue(aProduct({ deleted: true }));
    mocks.restore.mockResolvedValue(
      aProduct({
        documents: aProduct().documents.map((d) => ({ ...d, enabled: false })),
        documentsTurnedOff: [EXACT_ID],
      }),
    );
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Restore" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Restore Example CLI?",
    });
    expect(dialog.textContent).toContain(
      "A CIMD whose host MCP sign-in always rejects comes back turned off.",
    );
    fireEvent.click(within(dialog).getByRole("button", { name: "Restore" }));
    expect((await screen.findByRole("status")).textContent).toBe(
      "AI product restored. 1 CIMD was turned off because MCP sign-in always rejects its host.",
    );
  });

  it("says only that a product was restored when the restore turned nothing off", async () => {
    // The open page still shows the document on; a later change turned it off.
    mocks.get.mockResolvedValue(aProduct({ deleted: true }));
    mocks.restore.mockResolvedValue(
      aProduct({
        documents: aProduct().documents.map((d) => ({ ...d, enabled: false })),
        documentsTurnedOff: [],
      }),
    );
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Restore" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Restore Example CLI?",
    });
    fireEvent.click(within(dialog).getByRole("button", { name: "Restore" }));
    expect((await screen.findByRole("status")).textContent).toBe(
      "AI product restored.",
    );
  });

  it("is read-only for a deleted product except Restore", async () => {
    mocks.get.mockResolvedValue(aProduct({ deleted: true }));
    await openProductPage();
    expect(screen.getByRole("button", { name: "Restore" })).toBeTruthy();
    for (const name of [
      "Edit",
      "Delete",
      "Add CIMD",
      "Turn on Example connectors",
      "Delete Example sign-in",
    ]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
  });

  it("keeps typed changes after someone else saves, and saves from their version", async () => {
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    type(dialog, "Name", "Mine");

    mocks.get.mockResolvedValue(
      aProduct({ displayName: "Theirs", revision: "2026-03-01T00:00:00.5Z" }),
    );
    mocks.update.mockRejectedValueOnce(
      serviceError(
        409,
        "conflict",
        "Someone changed this AI product after you opened it. Check their changes, then save again.",
      ),
    );
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    expect((await within(dialog).findByRole("alert")).textContent).toBe(
      "This AI product changed while you were editing. Your changes are still here. Check the latest version, then save again. Someone else also changed: Name. Saving will replace their change.",
    );
    expect((field(dialog, "Name") as HTMLInputElement).value).toBe("Mine");
    // The page behind the open dialog shows their version.
    expect(
      await screen.findByRole("heading", {
        level: 1,
        name: "Theirs",
        hidden: true,
      }),
    ).toBeTruthy();

    mocks.update.mockResolvedValueOnce(aProduct({ displayName: "Mine" }));
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    expect((await screen.findByRole("status")).textContent).toBe(
      "Changes saved.",
    );
    expect(mocks.update).toHaveBeenCalledTimes(2);
    expect(mocks.update).toHaveBeenNthCalledWith(
      1,
      expect.objectContaining({ revision: "2026-02-01T00:00:00.123456Z" }),
    );
    expect(mocks.update).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({
        revision: "2026-03-01T00:00:00.5Z",
        displayName: "Mine",
      }),
    );
  });

  it("refetches a review list whose first read started before a delete", async () => {
    let finishDelete: (product: AdminAIProduct) => void = () => {};
    mocks.removeDocument.mockReturnValue(
      new Promise<AdminAIProduct>((resolve) => {
        finishDelete = resolve;
      }),
    );
    const { router } = await openProductPage();
    fireEvent.click(
      screen.getByRole("button", { name: "Delete Example sign-in" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "Delete Example sign-in?",
    });
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Delete CIMD" }),
    );
    await waitFor(() => expect(mocks.removeDocument).toHaveBeenCalledTimes(1));

    let finishStaleRead: (value: {
      candidates: AdminCIMDClientCandidate[];
      truncated: boolean;
    }) => void = () => {};
    mocks.listCandidates
      .mockReturnValueOnce(
        new Promise((resolve) => {
          finishStaleRead = resolve;
        }),
      )
      .mockResolvedValue({
        candidates: [
          {
            id: "0190aaaa-0000-7000-8000-000000000001",
            url: "https://example.test/client.json",
            clientName: "Reopened Agent",
            status: "pending",
            firstSeenAt: new Date("2026-10-01T00:00:00Z"),
            lastSeenAt: new Date("2026-11-01T00:00:00Z"),
            issuerCount: 1,
            organizationCount: 1,
            platformWide: false,
          },
        ],
        truncated: false,
      });
    await act(() => router.navigate({ to: "/ai-clients/review" }));
    await waitFor(() => expect(mocks.listCandidates).toHaveBeenCalledTimes(1));

    await act(async () => {
      finishDelete(aProduct());
    });
    await act(async () => {
      finishStaleRead({ candidates: [], truncated: false });
      await new Promise<void>((resolve) => {
        setTimeout(() => resolve(), 20);
      });
    });

    expect(await screen.findByText("Reopened Agent")).toBeTruthy();
  });

  it("keeps a dialog open while it saves", async () => {
    let finish: (product: AdminAIProduct) => void = () => {};
    mocks.update.mockReturnValue(
      new Promise<AdminAIProduct>((resolve) => {
        finish = resolve;
      }),
    );
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    const saving = await within(dialog).findByRole("button", {
      name: "Saving…",
    });
    expect(saving.hasAttribute("disabled")).toBe(true);
    const cancel = within(dialog).getByRole("button", { name: "Cancel" });
    expect(cancel.hasAttribute("disabled")).toBe(true);
    expect(within(dialog).queryByRole("button", { name: "Close" })).toBeNull();

    fireEvent.click(cancel);
    fireEvent.keyDown(dialog, { key: "Escape" });
    fireEvent.pointerDown(document.body);
    expect(screen.getByRole("dialog", { name: "Edit Example CLI" })).toBe(
      dialog,
    );

    await act(async () => finish(aProduct()));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("closes a refused delete and shows the page as it now is", async () => {
    mocks.remove.mockImplementation(async () => {
      mocks.get.mockResolvedValue(aProduct({ deleted: true }));
      throw serviceError(
        409,
        "conflict",
        "This AI product is already deleted.",
      );
    });
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Delete Example CLI?",
    });
    expect(dialog.textContent).toContain(
      "Another AI product can't add their URLs unless you restore this one and delete them.",
    );
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Delete AI product" }),
    );
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect((await screen.findByRole("status")).textContent).toBe(
      "This AI product is already deleted.",
    );
    expect(await screen.findByRole("button", { name: "Restore" })).toBeTruthy();
  });

  it("drops an open dialog when moving to another product", async () => {
    mocks.get.mockImplementation(async (id: string) =>
      id === "other-tool"
        ? aProduct({ id: "other-tool", displayName: "Other Tool" })
        : aProduct(),
    );
    const { router } = await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    type(dialog, "Name", "Half typed");

    await act(() =>
      router.navigate({
        to: "/ai-clients/products/$productId",
        params: { productId: "other-tool" },
      }),
    );
    await screen.findByRole("heading", { level: 1, name: "Other Tool" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const next = await screen.findByRole("dialog", { name: "Edit Other Tool" });
    expect((field(next, "Name") as HTMLInputElement).value).toBe("Other Tool");
  });

  it("shows why a document could not be added", async () => {
    mocks.addDocument.mockRejectedValue(
      serviceError(
        409,
        "conflict",
        "The deleted AI product Old Tool still holds this CIMD URL. Restore it and delete that CIMD first.",
      ),
    );
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Add CIMD" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Add a CIMD to Example CLI",
    });
    type(dialog, "CIMD URL", "https://old.example.test/client.json");
    type(dialog, "Client name", "Old");
    fireEvent.click(within(dialog).getByRole("button", { name: "Add CIMD" }));
    expect((await within(dialog).findByRole("alert")).textContent).toContain(
      "The deleted AI product Old Tool still holds this CIMD URL.",
    );
    expect(screen.getByRole("dialog")).toBe(dialog);
  });

  it("warns when turning off the last document that is on", async () => {
    await openProductPage();
    fireEvent.click(
      screen.getByRole("button", { name: "Turn off Example sign-in" }),
    );
    const dialog = await screen.findByRole("dialog", {
      name: "Turn off Example sign-in?",
    });
    expect(dialog.textContent).toContain(
      "This is the AI product's last CIMD that is on.",
    );
    expect(dialog.textContent).toContain(
      "organizations can't add its vendor key to their own AI tools.",
    );
    expect(dialog.textContent).toContain(
      "Tools that already name it can still be edited.",
    );
    expect(dialog.textContent).not.toContain("can't save changes");
    expect(dialog.textContent).toContain(
      "Within about a minute, issuers that only admit catalog clients stop admitting client_ids through this CIMD, and servers stop recognizing them through it.",
    );
  });

  it("disables Edit when the server sends no revision", async () => {
    mocks.get.mockResolvedValue(aProduct({ revision: undefined }));
    await openProductPage();
    const edit = screen.getByRole("button", { name: "Edit" });
    expect(edit.hasAttribute("disabled")).toBe(true);
    expect(
      screen.getByText(
        "Editing is not available yet. Try again in a few minutes.",
      ),
    ).toBeTruthy();
    expect(screen.getByRole("button", { name: "Delete" })).toBeTruthy();
  });

  it("rebases a refused edit on the other person's version", async () => {
    mocks.get.mockResolvedValue(aProduct({ binaries: ["original"] }));
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    type(dialog, "Name", "Renamed");

    mocks.get.mockResolvedValue(
      aProduct({ binaries: ["original", "concurrent"], revision: "r2" }),
    );
    mocks.update.mockRejectedValueOnce(
      serviceError(
        409,
        "conflict",
        "Someone changed this AI product after you opened it.",
      ),
    );
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    const alert = await within(dialog).findByRole("alert");
    expect(alert.textContent).not.toContain("Someone else also changed");
    await waitFor(() =>
      expect(
        (field(dialog, "Binary names (on PATH)") as HTMLTextAreaElement).value,
      ).toBe("original\nconcurrent"),
    );
    expect((field(dialog, "Name") as HTMLInputElement).value).toBe("Renamed");

    mocks.update.mockResolvedValueOnce(aProduct({ displayName: "Renamed" }));
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    expect((await screen.findByRole("status")).textContent).toBe(
      "Changes saved.",
    );
    expect(mocks.update).toHaveBeenLastCalledWith(
      expect.objectContaining({
        revision: "r2",
        displayName: "Renamed",
        binaries: ["original", "concurrent"],
      }),
    );
  });

  it("shows a rule's refusal after an earlier refusal from someone else's save", async () => {
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    type(dialog, "Name", "Mine");

    mocks.get.mockResolvedValue(aProduct({ revision: "r2" }));
    mocks.update.mockRejectedValueOnce(
      serviceError(
        409,
        "conflict",
        "Someone changed this AI product after you opened it.",
      ),
    );
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    expect((await within(dialog).findByRole("alert")).textContent).toContain(
      "This AI product changed while you were editing.",
    );

    const rule =
      '1 organization has their own AI tool with the ID "example-cli". Adding this AI product to devices would replace it.';
    mocks.update.mockRejectedValueOnce(serviceError(409, "conflict", rule));
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    await waitFor(() =>
      expect(within(dialog).getByRole("alert").textContent).toContain(rule),
    );
    expect(within(dialog).getByRole("alert").textContent).not.toContain(
      "changed while you were editing",
    );
    expect(mocks.update).toHaveBeenLastCalledWith(
      expect.objectContaining({ revision: "r2" }),
    );
  });

  it("says when a save had nothing to change", async () => {
    mocks.update.mockResolvedValue(aProduct());
    await openProductPage();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Edit Example CLI",
    });
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Save changes" }),
    );
    expect((await screen.findByRole("status")).textContent).toBe(
      "No changes to save.",
    );
  });
});
