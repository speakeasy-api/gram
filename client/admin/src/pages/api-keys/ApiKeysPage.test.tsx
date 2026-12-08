import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { focusManager } from "@tanstack/react-query";
import { Outlet, createRootRoute, createRoute } from "@tanstack/react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { ApiKeysPage } from "./ApiKeysPage";
import { IdleRevocationRunProvider } from "./IdleRevocationRunProvider";
import { apiKeysSearch } from "./apiKeysSearch";
import { GramAdminError } from "@/lib/gramAdminApi";
import { renderRouteTree } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  previewAPIKeyRevocation: vi.fn(),
  revokeAPIKeys: vi.fn(),
  searchAPIKeyRevocationTargets: vi.fn(),
  runIdleApiKeyRevocation: vi.fn(),
}));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return {
    ...actual,
    previewAPIKeyRevocation: mocks.previewAPIKeyRevocation,
    revokeAPIKeys: mocks.revokeAPIKeys,
    searchAPIKeyRevocationTargets: mocks.searchAPIKeyRevocationTargets,
  };
});

vi.mock("@/lib/gramAdminClient", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminClient")>();
  return {
    ...actual,
    runIdleApiKeyRevocation: mocks.runIdleApiKeyRevocation,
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
const other = {
  ...key,
  id: "00000000-0000-4000-8000-0000000000a2",
  name: "nightly-sync",
};
const idleKey = {
  ...key,
  id: "00000000-0000-4000-8000-0000000000a3",
  name: "stale-deploy",
};
const orgExample = {
  id: "org-example",
  name: "Example Org",
  slug: "example-org",
  organization_id: "org-example",
  organization_name: "Example Org",
  organization_slug: "example-org",
  internal: false,
  live_key_count: 3,
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.searchAPIKeyRevocationTargets.mockResolvedValue({
    targets: [orgExample],
  });
});
afterEach(cleanup);

const idleRun = {
  revoked: 1,
  loggedOnly: 0,
  outOfTime: false,
  stoppedOnError: false,
  revokedKeys: [
    {
      organizationId: "org-example",
      organizationSlug: "example-org",
      organizationName: "Example Org",
      id: idleKey.id,
      name: idleKey.name,
      keyPrefix: idleKey.key_prefix,
      createdAt: new Date("2026-01-01T00:00:00Z"),
    },
  ],
};

// Opens Idle keys and starts a run on demand.
async function runIdleRevocation() {
  fireEvent.mouseDown(screen.getByRole("tab", { name: "Idle keys" }));
  fireEvent.click(await screen.findByRole("button", { name: "Run now" }));
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Run now" }));
}

function revokeButton(): HTMLButtonElement {
  return screen.getByRole("button", {
    name: /^Revoke \d+ keys?$/,
  }) as HTMLButtonElement;
}

const rootRoute = createRootRoute({
  component: () => (
    <IdleRevocationRunProvider>
      <Outlet />
    </IdleRevocationRunProvider>
  ),
});
const apiKeysRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/api-keys",
  validateSearch: apiKeysSearch,
  component: ApiKeysPage,
});

const otherRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/users",
  component: () => <h1>Other page</h1>,
});

function panel(name: string): HTMLElement {
  const tab = screen.getByRole("tab", { name });
  const id = tab.getAttribute("aria-controls");
  const element = id ? document.getElementById(id) : null;
  if (!element) throw new Error(`no panel for ${name}`);
  return element;
}

describe("API keys page", () => {
  it("ties each tab to its panel", async () => {
    await renderRouteTree(rootRoute.addChildren([apiKeysRoute]), {
      initialPath: "/api-keys?view=idle",
    });

    const tab = screen.getByRole("tab", { name: "Idle keys", selected: true });
    const idle = screen.getByRole("tabpanel", { name: "Idle keys" });
    expect(tab.getAttribute("aria-controls")).toBe(idle.id);
    expect(screen.getByRole("heading", { name: "Idle API keys" })).toBeTruthy();
    expect(panel("Revoke").getAttribute("data-state")).toBe("inactive");
  });

  it("keeps the Revoke tab and its address across a look at Idle keys", async () => {
    const { router } = await renderRouteTree(
      rootRoute.addChildren([apiKeysRoute]),
      { initialPath: "/api-keys?scope=project" },
    );
    const revoke = panel("Revoke");
    expect(revoke.getAttribute("data-state")).toBe("active");

    fireEvent.mouseDown(screen.getByRole("tab", { name: "Idle keys" }));
    await screen.findByRole("heading", { name: "Idle API keys" });
    expect(router.state.location.search).toEqual({
      scope: "project",
      view: "idle",
    });

    fireEvent.mouseDown(screen.getByRole("tab", { name: "Revoke" }));
    await screen.findByRole("tab", { name: "Revoke", selected: true });
    // The same element, so the page and any revocation in flight never
    // unmounted.
    expect(panel("Revoke")).toBe(revoke);
    expect(revoke.getAttribute("data-state")).toBe("active");
    expect(router.state.location.search).toEqual({ scope: "project" });
    expect(screen.queryByRole("heading", { name: "Idle API keys" })).toBeNull();
  });

  it("cancels an unanswered confirmation when Revoke is hidden", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    const { router } = await renderRouteTree(
      rootRoute.addChildren([apiKeysRoute]),
      { initialPath: "/api-keys?scope=organization&value=example-org" },
    );
    await screen.findByText("ci-pipeline");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    await screen.findByRole("dialog");

    // As the back button would: the address moves to Idle keys while the
    // confirmation is open.
    await router.navigate({
      to: "/api-keys",
      search: { scope: "organization", value: "example-org", view: "idle" },
    });
    await screen.findByRole("heading", { name: "Idle API keys" });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(mocks.revokeAPIKeys).not.toHaveBeenCalled();
  });

  it("reloads the targeted preview after an idle run", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({
      keys: [idleKey, key, other],
    });
    mocks.runIdleApiKeyRevocation.mockResolvedValue({
      revoked: 1,
      loggedOnly: 0,
      outOfTime: false,
      stoppedOnError: false,
      revokedKeys: [
        {
          organizationId: "org-example",
          organizationSlug: "example-org",
          organizationName: "Example Org",
          id: idleKey.id,
          name: idleKey.name,
          keyPrefix: idleKey.key_prefix,
          createdAt: new Date("2026-01-01T00:00:00Z"),
        },
      ],
    });
    await renderRouteTree(rootRoute.addChildren([apiKeysRoute]), {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });
    await screen.findByText("nightly-sync");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(
      screen.getByRole("checkbox", { name: "Select nightly-sync" }),
    );
    expect(revokeButton().textContent).toBe("Revoke 2 keys");

    const reload = deferred<{ keys: (typeof key)[] }>();
    mocks.previewAPIKeyRevocation.mockReturnValue(reload.promise);
    fireEvent.mouseDown(screen.getByRole("tab", { name: "Idle keys" }));
    fireEvent.click(await screen.findByRole("button", { name: "Run now" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Run now" }));
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledTimes(2),
    );

    fireEvent.mouseDown(screen.getByRole("tab", { name: "Revoke" }));
    await screen.findByRole("tab", { name: "Revoke", selected: true });
    expect(revokeButton().disabled).toBe(true);

    reload.resolve({ keys: [key, other] });
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    expect(screen.queryByText("stale-deploy")).toBeNull();
    // The operator's unticked key stays unticked.
    expect(revokeButton().textContent).toBe("Revoke 1 key");
  });

  it("reads the targeted preview again when a read was in flight during an idle run", async () => {
    const first = deferred<{ keys: (typeof key)[] }>();
    const second = deferred<{ keys: (typeof key)[] }>();
    mocks.previewAPIKeyRevocation
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise);
    mocks.runIdleApiKeyRevocation.mockResolvedValue(idleRun);
    await renderRouteTree(rootRoute.addChildren([apiKeysRoute]), {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledTimes(1),
    );

    await runIdleRevocation();
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledTimes(2),
    );
    // The read from before the run answers late, with the old inventory.
    first.resolve({ keys: [idleKey, key] });
    fireEvent.mouseDown(screen.getByRole("tab", { name: "Revoke" }));
    await screen.findByRole("tab", { name: "Revoke", selected: true });
    expect(
      screen.queryByRole("button", { name: /^Revoke \d+ keys?$/ }),
    ).toBeNull();

    second.resolve({ keys: [key] });
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    expect(screen.queryByText("stale-deploy")).toBeNull();
    expect(revokeButton().textContent).toBe("Revoke 1 key");
  });

  it("reads the targeted preview again when a targeted revocation settles after an idle run", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key, other] });
    const post = deferred<{ revoked_keys: (typeof key)[] }>();
    mocks.revokeAPIKeys.mockReturnValue(post.promise);
    mocks.runIdleApiKeyRevocation.mockResolvedValue(idleRun);
    await renderRouteTree(rootRoute.addChildren([apiKeysRoute]), {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });
    await screen.findByText("nightly-sync");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    const confirmation = await screen.findByRole("dialog");
    fireEvent.click(
      within(confirmation).getByRole("button", { name: "Revoke 2 keys" }),
    );
    await waitFor(() => expect(mocks.revokeAPIKeys).toHaveBeenCalledTimes(1));

    // The idle run settles first. The read it starts captures the keys
    // before the targeted revocation commits, and answers after it.
    const stale = deferred<{ keys: (typeof key)[] }>();
    const fresh = deferred<{ keys: (typeof key)[] }>();
    mocks.previewAPIKeyRevocation
      .mockReturnValueOnce(stale.promise)
      .mockReturnValueOnce(fresh.promise);
    await runIdleRevocation();
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledTimes(2),
    );

    post.resolve({ revoked_keys: [key, other] });
    await waitFor(() =>
      expect(mocks.previewAPIKeyRevocation).toHaveBeenCalledTimes(3),
    );
    stale.resolve({ keys: [key, other] });
    fireEvent.mouseDown(screen.getByRole("tab", { name: "Revoke" }));
    await screen.findByRole("tab", { name: "Revoke", selected: true });
    // The late read never lands, and the revoked rows are not shown while the
    // read started after the revocation loads.
    const keysSection = screen.getByRole("region", { name: "Keys" });
    await new Promise((resolve) => {
      setTimeout(resolve, 50);
    });
    expect(within(keysSection).getByLabelText("Loading")).toBeTruthy();
    expect(within(keysSection).queryByText("ci-pipeline")).toBeNull();
    expect(within(keysSection).queryByText("nightly-sync")).toBeNull();

    fresh.resolve({ keys: [] });
    await within(keysSection).findByText(
      "No live API keys in organization Example Org.",
    );
    expect(within(keysSection).queryByText("ci-pipeline")).toBeNull();
    expect(within(keysSection).queryByText("nightly-sync")).toBeNull();
    expect(within(keysSection).queryByText(/Updating/)).toBeNull();
  });

  it("cancels an unanswered confirmation when a refresh withdraws the preview", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key] });
    await renderRouteTree(rootRoute.addChildren([apiKeysRoute]), {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });
    await screen.findByText("ci-pipeline");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    await screen.findByRole("dialog");

    // A focus refresh fails, so the rows the dialog names are withdrawn.
    mocks.previewAPIKeyRevocation.mockRejectedValue(new Error("preview down"));
    act(() => {
      focusManager.setFocused(false);
      focusManager.setFocused(true);
    });
    try {
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await screen.findByText(/preview down/);
      expect(mocks.revokeAPIKeys).not.toHaveBeenCalled();
    } finally {
      focusManager.setFocused(undefined);
    }
  });

  it("reports a targeted revocation that settles after leaving the page", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [key, other] });
    const post = deferred<{ revoked_keys: (typeof key)[] }>();
    mocks.revokeAPIKeys.mockReturnValue(post.promise);
    const { router } = await renderRouteTree(
      rootRoute.addChildren([apiKeysRoute, otherRoute]),
      { initialPath: "/api-keys?scope=organization&value=example-org" },
    );
    await screen.findByText("nightly-sync");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    const confirmation = await screen.findByRole("dialog");
    fireEvent.click(
      within(confirmation).getByRole("button", { name: "Revoke 2 keys" }),
    );
    await waitFor(() => expect(mocks.revokeAPIKeys).toHaveBeenCalledTimes(1));

    await router.navigate({ to: "/users" });
    await screen.findByRole("heading", { name: "Other page" });
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [] });
    post.resolve({ revoked_keys: [key, other] });

    await router.navigate({
      to: "/api-keys",
      search: { scope: "organization", value: "example-org" },
    });
    const revoked = await screen.findByRole("region", { name: "Revoked" });
    expect(
      within(revoked).getByText(
        /Revoked 2 API keys in organization Example Org/,
      ),
    ).toBeTruthy();
    const keysSection = screen.getByRole("region", { name: "Keys" });
    await within(keysSection).findByText(
      "No live API keys in organization Example Org.",
    );
  });

  it("keeps another organization's actions when returning through its link after a revocation", async () => {
    const orgOther = {
      ...orgExample,
      id: "org-other",
      name: "Other Org",
      slug: "other-org",
      organization_id: "org-other",
      organization_name: "Other Org",
      organization_slug: "other-org",
    };
    const otherOrgKey = {
      ...key,
      id: "00000000-0000-4000-8000-0000000000b1",
      organization_id: "org-other",
      name: "other-org-key",
    };
    mocks.searchAPIKeyRevocationTargets.mockImplementation(
      async (_scope: string, query: string) => ({
        targets: query === "other-org" ? [orgOther] : [orgExample],
      }),
    );
    mocks.previewAPIKeyRevocation.mockImplementation(
      async (_scope: string, values: string[]) => ({
        keys: values.includes("org-other") ? [otherOrgKey] : [key, other],
      }),
    );
    mocks.revokeAPIKeys.mockResolvedValue({ revoked_keys: [key, other] });
    const { router } = await renderRouteTree(
      rootRoute.addChildren([apiKeysRoute, otherRoute]),
      { initialPath: "/api-keys?scope=organization&value=example-org" },
    );
    await screen.findByText("nightly-sync");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    const confirmation = await screen.findByRole("dialog");
    fireEvent.click(
      within(confirmation).getByRole("button", { name: "Revoke 2 keys" }),
    );
    await screen.findByRole("region", { name: "Revoked" });

    await router.navigate({ to: "/users" });
    await screen.findByRole("heading", { name: "Other page" });
    await router.navigate({
      to: "/api-keys",
      search: { scope: "organization", value: "other-org" },
    });

    await screen.findByText("other-org-key");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    expect(revokeButton().textContent).toBe("Revoke 1 key");
    const revoked = screen.getByRole("region", { name: "Revoked" });
    expect(
      within(revoked).getByText(
        /Revoked 2 API keys in organization Example Org/,
      ),
    ).toBeTruthy();
    expect(
      within(revoked).queryByRole("button", { name: "Start over" }),
    ).toBeNull();

    fireEvent.click(within(revoked).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByRole("region", { name: "Revoked" })).toBeNull();
    expect(screen.getByText("other-org-key")).toBeTruthy();
    expect(revokeButton().disabled).toBe(false);
  });

  it("names the organization of a lost revocation answer on another organization's page", async () => {
    const orgOther = {
      ...orgExample,
      id: "org-other",
      name: "Other Org",
      slug: "other-org",
      organization_id: "org-other",
      organization_name: "Other Org",
      organization_slug: "other-org",
    };
    const otherOrgKey = {
      ...key,
      id: "00000000-0000-4000-8000-0000000000b1",
      organization_id: "org-other",
      name: "other-org-key",
    };
    mocks.searchAPIKeyRevocationTargets.mockImplementation(
      async (_scope: string, query: string) => ({
        targets: query === "other-org" ? [orgOther] : [orgExample],
      }),
    );
    mocks.previewAPIKeyRevocation.mockImplementation(
      async (_scope: string, values: string[]) => ({
        keys: values.includes("org-other") ? [otherOrgKey] : [key, other],
      }),
    );
    mocks.revokeAPIKeys.mockRejectedValue(new Error("network down"));
    const { router } = await renderRouteTree(
      rootRoute.addChildren([apiKeysRoute, otherRoute]),
      { initialPath: "/api-keys?scope=organization&value=example-org" },
    );
    await screen.findByText("nightly-sync");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    const confirmation = await screen.findByRole("dialog");
    fireEvent.click(
      within(confirmation).getByRole("button", { name: "Revoke 2 keys" }),
    );
    await screen.findByText(/The outcome is unknown/);

    await router.navigate({ to: "/users" });
    await screen.findByRole("heading", { name: "Other page" });
    await router.navigate({
      to: "/api-keys",
      search: { scope: "organization", value: "other-org" },
    });

    await screen.findByText("other-org-key");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    const failures = screen.getAllByText(/The outcome is unknown/);
    expect(failures).toHaveLength(1);
    expect(failures[0]?.textContent).toMatch(
      /^The last revocation, in organization Example Org, did not finish:/,
    );
  });

  it("keeps a linked key's actions when another key with its display prefix was revoked", async () => {
    const first = `${key.key_prefix}_first_example_value`;
    const second = `${key.key_prefix}_second_example_value`;
    const sibling = {
      ...other,
      id: "00000000-0000-4000-8000-0000000000c1",
      name: "sibling-key",
    };
    let firstRevoked = false;
    mocks.previewAPIKeyRevocation.mockImplementation(
      async (_scope: string, values: string[]) => {
        if (values[0] === second) return { keys: [sibling] };
        return { keys: firstRevoked ? [] : [key] };
      },
    );
    mocks.revokeAPIKeys.mockImplementation(async () => {
      firstRevoked = true;
      return { revoked_keys: [key] };
    });
    const { router } = await renderRouteTree(
      rootRoute.addChildren([apiKeysRoute, otherRoute]),
      { initialPath: "/api-keys?scope=key" },
    );
    fireEvent.change(await screen.findByLabelText("API key or key ID"), {
      target: { value: first },
    });
    await screen.findByText("ci-pipeline");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    const confirmation = await screen.findByRole("dialog");
    fireEvent.click(
      within(confirmation).getByRole("button", { name: "Revoke 1 key" }),
    );
    await screen.findByRole("region", { name: "Revoked" });

    await router.navigate({ to: "/users" });
    await screen.findByRole("heading", { name: "Other page" });
    await router.navigate({
      to: "/api-keys",
      search: { scope: "key", value: second },
    });

    await screen.findByText("sibling-key");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    const revoked = screen.getByRole("region", { name: "Revoked" });
    expect(
      within(revoked).getByRole("button", { name: "Dismiss" }),
    ).toBeTruthy();
  });

  it("names the key of a refused revocation on a linked key whose preview fails", async () => {
    const linked = "00000000-0000-4000-8000-0000000000d1";
    mocks.previewAPIKeyRevocation.mockImplementation(
      async (_scope: string, values: string[]) => {
        if (values[0] === linked) throw new Error("Preview unavailable.");
        return { keys: [key] };
      },
    );
    mocks.revokeAPIKeys.mockRejectedValue(
      new GramAdminError(409, {}, "The key changed."),
    );
    const { router } = await renderRouteTree(
      rootRoute.addChildren([apiKeysRoute, otherRoute]),
      { initialPath: "/api-keys?scope=key" },
    );
    fireEvent.change(await screen.findByLabelText("API key or key ID"), {
      target: { value: key.id },
    });
    await screen.findByText("ci-pipeline");
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    const confirmation = await screen.findByRole("dialog");
    fireEvent.click(
      within(confirmation).getByRole("button", { name: "Revoke 1 key" }),
    );
    await screen.findByText(/The key changed\./);

    // Staff return through a link to another key, and its preview fails. The
    // kept error is not known to be about that key, so it names its own.
    await router.navigate({ to: "/users" });
    await screen.findByRole("heading", { name: "Other page" });
    await router.navigate({
      to: "/api-keys",
      search: { scope: "key", value: linked },
    });

    await screen.findByText("Preview unavailable.");
    expect(
      (
        await screen.findByText(
          new RegExp(`The last revocation, in key ${key.id}, did not finish`),
        )
      ).textContent,
    ).toContain("The key changed.");
  });

  it("cancels an unanswered confirmation when an idle run settles", async () => {
    mocks.previewAPIKeyRevocation.mockResolvedValue({ keys: [idleKey, key] });
    const run = deferred<typeof idleRun>();
    mocks.runIdleApiKeyRevocation.mockReturnValue(run.promise);
    await renderRouteTree(rootRoute.addChildren([apiKeysRoute]), {
      initialPath: "/api-keys?scope=organization&value=example-org",
    });
    await screen.findByText("stale-deploy");

    await runIdleRevocation();
    fireEvent.mouseDown(screen.getByRole("tab", { name: "Revoke" }));
    await screen.findByRole("tab", { name: "Revoke", selected: true });
    await waitFor(() => expect(revokeButton().disabled).toBe(false));
    fireEvent.click(revokeButton());
    await screen.findByRole("dialog");

    run.resolve(idleRun);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(mocks.revokeAPIKeys).not.toHaveBeenCalled();
  });
});
