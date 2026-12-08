import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { GramAdminError } from "@/lib/gramAdminApi";
import { routeTree } from "@/routeTree.gen";
import { renderRouteTree } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  previewAPIKeyRevocation: vi.fn(),
  revokeAPIKeys: vi.fn(),
  searchAPIKeyRevocationTargets: vi.fn(),
  listOrganizationMembers: vi.fn(),
}));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return {
    ...actual,
    previewAPIKeyRevocation: mocks.previewAPIKeyRevocation,
    revokeAPIKeys: mocks.revokeAPIKeys,
    searchAPIKeyRevocationTargets: mocks.searchAPIKeyRevocationTargets,
    listOrganizationMembers: mocks.listOrganizationMembers,
  };
});

const key = {
  id: "00000000-0000-4000-8000-0000000000a1",
  organization_id: "org-example",
  organization_internal: false,
  name: "ci-pipeline",
  key_prefix: "gram_local_ab12c",
  scopes: ["producer"],
  kind: "legacy" as const,
  created_at: "2026-01-01T00:00:00Z",
};

const orgExample = {
  id: "org-example",
  name: "Example Org",
  slug: "example-org",
  organization_id: "org-example",
  organization_name: "Example Org",
  organization_slug: "example-org",
  internal: false,
  live_key_count: 1,
};

const orgStaff = {
  id: "org-staff",
  name: "Staff Org",
  slug: "staff-org",
  organization_id: "org-staff",
  organization_name: "Staff Org",
  organization_slug: "staff-org",
  internal: true,
  live_key_count: 2,
};

const project = {
  id: "00000000-0000-4000-8000-0000000000b1",
  name: "Billing",
  slug: "billing",
  organization_id: "org-example",
  organization_name: "Example Org",
  organization_slug: "example-org",
  internal: false,
  live_key_count: 1,
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

// The preview loads by itself once a target is set.
async function keysLoaded() {
  await waitFor(() => expect(mocks.previewAPIKeyRevocation).toHaveBeenCalled());
}

describe("RevokeApiKeysPage", () => {
  beforeEach(() => {
    mocks.previewAPIKeyRevocation.mockReset();
    mocks.revokeAPIKeys.mockReset();
    mocks.searchAPIKeyRevocationTargets.mockReset();
    mocks.searchAPIKeyRevocationTargets.mockImplementation(
      (scope: string, q: string) =>
        Promise.resolve({
          targets:
            scope === "project"
              ? [project]
              : [orgExample, orgStaff].filter(
                  (org) => !q || org.id === q || org.slug === q,
                ),
        }),
    );
    mocks.listOrganizationMembers.mockReset();
    mocks.listOrganizationMembers.mockImplementation((id: string) =>
      Promise.resolve({
        members: [
          {
            id: `user-${id}`,
            email: `${id}@example.com`,
            display_name: id === "org-staff" ? "=cmd" : "Ada, L",
            created_at: "2026-01-01T00:00:00Z",
            updated_at: "2026-01-01T00:00:00Z",
          },
        ],
        truncated: id === "org-staff",
      }),
    );
  });
  afterEach(cleanup);

  it("revokes exactly the previewed keys", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    mocks.revokeAPIKeys.mockResolvedValue({
      revoked_count: 1,
      revoked_keys: [key],
    });
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });

    await keysLoaded();
    expect(await screen.findByText("ci-pipeline")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Revoke 1 key" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain("organization Example Org");
    fireEvent.click(
      screen.getAllByRole("button", { name: "Revoke 1 key" }).at(-1)!,
    );

    await waitFor(() =>
      expect(mocks.revokeAPIKeys).toHaveBeenCalledWith(
        "organization",
        ["org-example"],
        [key.id],
      ),
    );
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledTimes(2),
    );
    expect(
      screen.getByRole("region", { name: "Revoked" }).textContent,
    ).toContain("Revoked 1 API key in organization Example Org");
  });

  it("offers fresh live key counts in the picker after a revocation", async () => {
    mocks.searchAPIKeyRevocationTargets.mockResolvedValue({
      targets: [orgExample],
    });
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    mocks.revokeAPIKeys.mockResolvedValue({
      revoked_count: 1,
      revoked_keys: [key],
    });
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization",
    });

    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );
    fireEvent.click(await screen.findByRole("option", { name: /1 live key/ }));
    fireEvent.keyDown(document.activeElement ?? document.body, {
      key: "Escape",
    });
    await keysLoaded();
    await screen.findByText("ci-pipeline");
    fireEvent.click(
      await screen.findByRole("button", { name: "Revoke 1 key" }),
    );
    await screen.findByRole("dialog");
    fireEvent.click(
      screen.getAllByRole("button", { name: "Revoke 1 key" }).at(-1)!,
    );
    await screen.findByText(/no\s+longer authenticate/);

    const refreshed = deferred<{ targets: (typeof orgExample)[] }>();
    mocks.searchAPIKeyRevocationTargets.mockReturnValue(refreshed.promise);
    fireEvent.keyDown(document.activeElement ?? document.body, {
      key: "Escape",
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove Example Org" }));
    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 0);
    });
    expect(screen.queryByRole("option", { name: /1 live key/ })).toBeNull();
    refreshed.resolve({ targets: [{ ...orgExample, live_key_count: 0 }] });
    expect(
      await screen.findByRole("option", { name: /0 live keys/ }),
    ).toBeTruthy();
  });

  it("lists an organization's members when its chip is opened", async () => {
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization",
    });
    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );
    fireEvent.click(await screen.findByRole("option", { name: /Staff Org/ }));
    fireEvent.keyDown(document.activeElement ?? document.body, {
      key: "Escape",
    });
    const chip = within(
      await screen.findByRole("list", { name: "Selected organizations" }),
    ).getByRole("button", { name: /^Org Staff Org/ });
    fireEvent.click(chip);
    // The roster stops at 200 members and says so.
    const roster = await screen.findByRole("region", {
      name: /Members of Staff Org/,
    });
    await waitFor(() =>
      expect(roster.textContent).toContain("org-staff@example.com"),
    );
    expect(await screen.findByText(/\(1\+\)/)).toBeTruthy();
  });

  it("badges a key of the staff organization found by its ID", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({
      keys: [{ ...key, organization_internal: true }],
    });
    await renderRouteTree(routeTree, { initialPath: "/api-keys?scope=key" });

    fireEvent.change(screen.getByLabelText("API key or key ID"), {
      target: { value: key.id },
    });
    await keysLoaded();
    const row = (await screen.findByText("ci-pipeline")).closest("tr")!;
    expect(row.textContent).toContain("Internal");
  });

  it("keeps a manual pick made before a linked target's lookup answers", async () => {
    const lookup = deferred<{ targets: (typeof orgExample)[] }>();
    mocks.searchAPIKeyRevocationTargets.mockImplementation(
      (_scope: string, q: string) =>
        q === "example-org"
          ? lookup.promise
          : Promise.resolve({ targets: [orgExample, orgStaff] }),
    );
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });

    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );
    fireEvent.click(await screen.findByRole("option", { name: /Staff Org/ }));
    lookup.resolve({ targets: [orgExample] });
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 0);
    });

    const selected = await screen.findByRole("list", {
      name: "Selected organizations",
    });
    expect(selected.textContent).toContain("Staff Org");
    expect(selected.textContent).not.toContain("Example Org");
  });

  it("never offers a project while organizations are still loading", async () => {
    const organizations = deferred<{ targets: (typeof orgExample)[] }>();
    mocks.searchAPIKeyRevocationTargets.mockImplementation((scope: string) =>
      scope === "project"
        ? Promise.resolve({ targets: [project] })
        : organizations.promise,
    );
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=project",
    });

    fireEvent.click(screen.getByRole("combobox", { name: "Add projects" }));
    expect(await screen.findByRole("option", { name: /Billing/ })).toBeTruthy();
    fireEvent.keyDown(document.activeElement ?? document.body, {
      key: "Escape",
    });
    fireEvent.mouseDown(screen.getByRole("tab", { name: "Organizations" }));
    fireEvent.click(
      await screen.findByRole("combobox", { name: "Add organizations" }),
    );
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 0);
    });
    expect(screen.queryByRole("option", { name: /Billing/ })).toBeNull();
    organizations.resolve({ targets: [orgExample] });
    expect(
      await screen.findByRole("option", { name: /Example Org/ }),
    ).toBeTruthy();
  });

  it("revokes only the keys the operator keeps selected", async () => {
    const other = {
      ...key,
      id: "00000000-0000-4000-8000-0000000000a2",
      name: "nightly-sync",
      litellm_instance_name: "team-proxy",
    };
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key, other] });
    mocks.revokeAPIKeys.mockResolvedValue({
      revoked_count: 1,
      revoked_keys: [key],
    });
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });

    await keysLoaded();
    expect(await screen.findByText("2 of 2 selected")).toBeTruthy();
    const all = screen.getByRole("checkbox", { name: "Select all keys" });
    expect(all.getAttribute("aria-checked")).toBe("true");

    fireEvent.click(
      screen.getByRole("checkbox", { name: "Select nightly-sync" }),
    );
    expect(await screen.findByText("1 of 2 selected")).toBeTruthy();
    expect(all.getAttribute("aria-checked")).toBe("mixed");

    fireEvent.click(screen.getByRole("button", { name: "Select all" }));
    expect(await screen.findByText("2 of 2 selected")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Deselect all" }));
    expect(await screen.findByText("0 of 2 selected")).toBeTruthy();
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name: "Revoke 0 keys" })
        .disabled,
    ).toBe(true);

    fireEvent.click(screen.getByRole("button", { name: "Select all" }));
    expect(await screen.findByText("2 of 2 selected")).toBeTruthy();
    fireEvent.click(
      screen.getByRole("checkbox", { name: "Select nightly-sync" }),
    );

    fireEvent.click(screen.getByRole("button", { name: "Revoke 1 key" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain(
      "It leaves the 1 unselected previewed key untouched",
    );
    expect(dialog.textContent).toContain("ci-pipeline");
    expect(dialog.textContent).not.toContain("team-proxy");
    fireEvent.click(
      screen.getAllByRole("button", { name: "Revoke 1 key" }).at(-1)!,
    );

    await waitFor(() =>
      expect(mocks.revokeAPIKeys).toHaveBeenCalledWith(
        "organization",
        ["org-example"],
        [key.id],
      ),
    );
  });

  it("discloses the LiteLLM instance a revocation retires", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({
      keys: [{ ...key, litellm_instance_name: "team-proxy" }],
    });
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization&value=org-example",
    });

    await keysLoaded();
    expect(await screen.findByText("team-proxy")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Revoke 1 key" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain(
      "retires the LiteLLM instance team-proxy",
    );
    expect(dialog.textContent).toContain("create a replacement");
  });

  it("drops a late preview error once the operator moved to another scope", async () => {
    const pending = deferred<never>();
    mocks.previewAPIKeyRevocation.mockReturnValue(pending.promise);
    await renderRouteTree(routeTree, {
      initialPath: `/api-keys?scope=project&value=${project.id}`,
    });

    await keysLoaded();
    fireEvent.mouseDown(screen.getByRole("tab", { name: "Organizations" }));
    pending.reject(new Error("project must be a project ID"));

    await waitFor(() =>
      expect(
        screen
          .getByRole("tab", { name: "Organizations" })
          .getAttribute("aria-selected"),
      ).toBe("true"),
    );
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 0);
    });
    expect(screen.queryByText("project must be a project ID")).toBeNull();
  });

  it("locks the target while a revocation runs", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    const pending = deferred<{
      revoked_count: number;
      revoked_keys: (typeof key)[];
    }>();
    mocks.revokeAPIKeys.mockReturnValue(pending.promise);
    await renderRouteTree(routeTree, {
      initialPath: `/api-keys?scope=project&value=${project.id}`,
    });

    await keysLoaded();
    await screen.findByText("ci-pipeline");
    fireEvent.click(screen.getByRole("button", { name: "Revoke 1 key" }));
    await screen.findByRole("dialog");
    fireEvent.click(
      screen.getAllByRole("button", { name: "Revoke 1 key" }).at(-1)!,
    );

    const organization = () =>
      screen.getByRole<HTMLButtonElement>("tab", { name: "Organizations" });
    await waitFor(() => expect(organization().disabled).toBe(true));
    expect(
      screen.getByRole<HTMLButtonElement>("checkbox", {
        name: "Select all keys",
      }).disabled,
    ).toBe(true);
    expect(
      screen.getByRole<HTMLButtonElement>("checkbox", {
        name: "Select ci-pipeline",
      }).disabled,
    ).toBe(true);
    pending.resolve({ revoked_count: 1, revoked_keys: [key] });
    await waitFor(() => expect(organization().disabled).toBe(false));
  });

  it("picks several organizations by name and badges internal ones", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization",
    });

    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );
    fireEvent.click(await screen.findByRole("option", { name: /Example Org/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Staff Org/ }));

    const selected = await screen.findByRole("list", {
      name: "Selected organizations",
    });
    expect(selected.textContent).toContain("Example Org");
    expect(selected.textContent).toContain("Staff Org");
    expect(selected.textContent).toContain("Internal");

    await keysLoaded();
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledWith(
        "organization",
        ["org-example", "org-staff"],
      ),
    );
  });

  it("keeps an unticked key unticked while its organization is removed and added back", async () => {
    const staffKey = {
      ...key,
      id: "00000000-0000-4000-8000-0000000000a3",
      organization_id: "org-staff",
      name: "staff-bot",
    };
    mocks.previewAPIKeyRevocation.mockImplementation(
      (_scope: string, values: string[]) =>
        Promise.resolve({
          keys: [key, staffKey].filter((k) =>
            values.includes(k.organization_id),
          ),
        }),
    );
    mocks.revokeAPIKeys.mockResolvedValue({
      revoked_count: 1,
      revoked_keys: [staffKey],
    });
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization",
    });

    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );
    fireEvent.click(await screen.findByRole("option", { name: /Example Org/ }));
    fireEvent.click(await screen.findByRole("option", { name: /Staff Org/ }));
    expect(await screen.findByText("2 of 2 selected")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("checkbox", { name: "Select ci-pipeline" }),
    );
    expect(await screen.findByText("1 of 2 selected")).toBeTruthy();

    fireEvent.keyDown(document.activeElement ?? document.body, {
      key: "Escape",
    });
    fireEvent.click(screen.getByRole("button", { name: "Remove Example Org" }));
    expect(await screen.findByText("1 of 1 selected")).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: "Select staff-bot" }));
    expect(await screen.findByText("0 of 1 selected")).toBeTruthy();
    fireEvent.click(screen.getByRole("checkbox", { name: "Select staff-bot" }));
    expect(await screen.findByText("1 of 1 selected")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );
    fireEvent.click(await screen.findByRole("option", { name: /Example Org/ }));
    expect(await screen.findByText("1 of 2 selected")).toBeTruthy();
    expect(
      screen
        .getByRole("checkbox", { name: "Select ci-pipeline" })
        .getAttribute("aria-checked"),
    ).toBe("false");

    fireEvent.click(screen.getByRole("button", { name: "Revoke 1 key" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain("staff-bot");
    expect(dialog.textContent).not.toContain("ci-pipeline");
    fireEvent.click(
      screen.getAllByRole("button", { name: "Revoke 1 key" }).at(-1)!,
    );
    await waitFor(() =>
      expect(mocks.revokeAPIKeys).toHaveBeenCalledWith(
        "organization",
        ["org-staff", "org-example"],
        [staffKey.id],
      ),
    );
  });

  it("locks the selection controls until a new target's preview settles", async () => {
    const staffKey = {
      ...key,
      id: "00000000-0000-4000-8000-0000000000a3",
      organization_id: "org-staff",
      name: "staff-bot",
    };
    const combined = deferred<{ keys: (typeof key)[] }>();
    mocks.previewAPIKeyRevocation.mockImplementation(
      (_scope: string, values: string[]) =>
        values.length === 1
          ? Promise.resolve({ keys: [key] })
          : combined.promise,
    );
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });
    expect(await screen.findByText("1 of 1 selected")).toBeTruthy();

    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );
    fireEvent.click(await screen.findByRole("option", { name: /Staff Org/ }));
    await waitFor(() =>
      expect(
        screen.getByRole<HTMLButtonElement>("button", { name: "Deselect all" })
          .disabled,
      ).toBe(true),
    );
    expect(
      screen.getByRole<HTMLButtonElement>("checkbox", {
        name: "Select ci-pipeline",
      }).disabled,
    ).toBe(true);

    combined.resolve({ keys: [key, staffKey] });
    expect(await screen.findByText("2 of 2 selected")).toBeTruthy();
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name: "Deselect all" })
        .disabled,
    ).toBe(false);
  });

  it("hides the keys and offers no revocation when a refresh fails", async () => {
    mocks.previewAPIKeyRevocation
      .mockResolvedValueOnce({ keys: [key] })
      .mockRejectedValueOnce(new Error("Preview failed"));
    mocks.revokeAPIKeys.mockRejectedValue(
      new GramAdminError(
        409,
        { message: "a selected key is no longer revocable" },
        "gram admin 409 Conflict",
      ),
    );
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });
    await screen.findByText("ci-pipeline");
    fireEvent.click(screen.getByRole("button", { name: "Revoke 1 key" }));
    await screen.findByRole("dialog");
    fireEvent.click(
      screen.getAllByRole("button", { name: "Revoke 1 key" }).at(-1)!,
    );

    expect(await screen.findByText("Preview failed")).toBeTruthy();
    expect(
      (await screen.findAllByText(/Nothing was revoked/)).length,
    ).toBeGreaterThan(0);
    expect(screen.queryByText("ci-pipeline")).toBeNull();
    expect(
      screen.queryByRole("button", { name: /^Revoke \d+ key/ }),
    ).toBeNull();
  });

  it("says the outcome is unknown when the revocation's answer is lost", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    mocks.revokeAPIKeys.mockRejectedValue(new TypeError("Failed to fetch"));
    await renderRouteTree(routeTree, {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });
    await screen.findByText("ci-pipeline");
    fireEvent.click(screen.getByRole("button", { name: "Revoke 1 key" }));
    await screen.findByRole("dialog");
    fireEvent.click(
      screen.getAllByRole("button", { name: "Revoke 1 key" }).at(-1)!,
    );

    const message = await screen.findByText(/The outcome is unknown/);
    expect(message.textContent).toContain("audit log");
    expect(message.textContent).not.toContain("Nothing was revoked");
  });

  it("keeps a refused single-key revocation's error on that key, named in Bearer form", async () => {
    // The server accepts a Bearer-form key; the page matches the kept
    // revocation by the key ID the preview resolved, not by the text typed.
    const pasted = `Bearer ${key.key_prefix}_example_secret_value`;
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    mocks.revokeAPIKeys.mockRejectedValue(
      new GramAdminError(409, {}, "The key changed."),
    );
    await renderRouteTree(routeTree, { initialPath: "/api-keys?scope=key" });

    fireEvent.change(screen.getByLabelText("API key or key ID"), {
      target: { value: pasted },
    });
    await screen.findByText("ci-pipeline");
    await waitFor(() =>
      expect(
        (
          screen.getByRole("button", {
            name: "Revoke 1 key",
          }) as HTMLButtonElement
        ).disabled,
      ).toBe(false),
    );
    fireEvent.click(screen.getByRole("button", { name: "Revoke 1 key" }));
    await screen.findByRole("dialog");
    fireEvent.click(
      screen.getAllByRole("button", { name: "Revoke 1 key" }).at(-1)!,
    );

    // The list reads again; once the key is back on screen, the error sits
    // beside its actions, unprefixed, because the kept target matches it.
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledTimes(2),
    );
    await waitFor(() =>
      expect(
        within(
          screen.getByRole("region", { name: "Revoke selected keys" }),
        ).getByText(/Nothing was revoked/).textContent,
      ).not.toContain("The last revocation"),
    );
    expect(screen.queryByText(/The last revocation/)).toBeNull();
    expect(mocks.revokeAPIKeys).toHaveBeenCalledWith("key", [pasted], [key.id]);
  });

  it("never sends a linked project as an organization after a scope-less link", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    const { router } = await renderRouteTree(routeTree, {
      initialPath: `/api-keys?scope=project&value=${project.id}`,
    });
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledWith("project", [
        project.id,
      ]),
    );

    await act(async () => {
      await router.navigate({ to: "/api-keys" });
    });
    await waitFor(() =>
      expect(
        screen
          .getByRole("tab", { name: "Organizations" })
          .getAttribute("aria-selected"),
      ).toBe("true"),
    );
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 200);
    });
    expect(mocks.previewAPIKeyRevocation).not.toHaveBeenCalledWith(
      "organization",
      [project.id],
    );
    expect(
      screen.queryByRole("list", { name: "Selected organizations" })
        ?.textContent ?? "",
    ).not.toContain("Billing");
  });
});
