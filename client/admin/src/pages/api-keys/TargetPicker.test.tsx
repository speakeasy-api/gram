import {
  act,
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { AdminAPIKeyRevocationTarget } from "@/lib/gramAdminApi";
import { renderWithApp } from "@/test/harness";

import { TargetPicker, type TargetScope } from "./TargetPicker";

const mocks = vi.hoisted(() => ({
  searchAPIKeyRevocationTargets: vi.fn(),
  listOrganizationMembers: vi.fn(),
}));

vi.mock("@/lib/gramAdminApi", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminApi")>();
  return {
    ...actual,
    searchAPIKeyRevocationTargets: mocks.searchAPIKeyRevocationTargets,
    listOrganizationMembers: mocks.listOrganizationMembers,
  };
});

const orgStaff: AdminAPIKeyRevocationTarget = {
  id: "org-staff",
  name: "Staff Org",
  slug: "staff-org",
  organization_id: "org-staff",
  organization_name: "Staff Org",
  organization_slug: "staff-org",
  internal: true,
  live_key_count: 2,
};

const orgIdle: AdminAPIKeyRevocationTarget = {
  ...orgStaff,
  id: "org-idle",
  name: "Idle Org",
  slug: "idle-org",
  organization_id: "org-idle",
  organization_name: "Idle Org",
  organization_slug: "idle-org",
  internal: false,
  live_key_count: 0,
};

type Targets = { targets: AdminAPIKeyRevocationTarget[] };

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => {
    resolve = res;
  });
  return { promise, resolve };
}

function Harness({
  scope,
  initial = [],
}: {
  scope: TargetScope;
  initial?: AdminAPIKeyRevocationTarget[];
}) {
  const [selected, setSelected] = useState(initial);
  return (
    <TargetPicker
      scope={scope}
      selected={selected}
      onChange={setSelected}
      disabled={false}
    />
  );
}

// Every browse (empty term) request waits until the test resolves it, so no
// browse response is cached when the search box is cleared.
function deferBrowse() {
  const pending: ReturnType<typeof deferred<Targets>>[] = [];
  const searches = new Map<string, AdminAPIKeyRevocationTarget[]>();
  mocks.searchAPIKeyRevocationTargets.mockImplementation(
    (_scope: string, q: string) => {
      if (q.trim() !== "") {
        return Promise.resolve({ targets: searches.get(q.trim()) ?? [] });
      }
      const browse = deferred<Targets>();
      pending.push(browse);
      return browse.promise;
    },
  );
  return {
    searchReturns(q: string, targets: AdminAPIKeyRevocationTarget[]) {
      searches.set(q, targets);
    },
    async resolveLatest(targets: AdminAPIKeyRevocationTarget[]) {
      await act(async () => pending.at(-1)!.resolve({ targets }));
    },
  };
}

async function searchFor(noun: string, q: string) {
  fireEvent.change(screen.getByPlaceholderText(`Search ${noun}s`), {
    target: { value: q },
  });
}

describe("TargetPicker", () => {
  beforeEach(() => {
    mocks.searchAPIKeyRevocationTargets.mockReset();
    mocks.listOrganizationMembers.mockReset();
    mocks.listOrganizationMembers.mockResolvedValue({
      members: [
        {
          id: "user-1",
          email: "member@example.com",
          display_name: "Ada L",
          created_at: "2026-01-01T00:00:00Z",
          updated_at: "2026-01-01T00:00:00Z",
        },
      ],
      truncated: true,
    });
  });
  afterEach(cleanup);

  it("opens the member roster on click into a focused, labelled region", async () => {
    await renderWithApp(<Harness scope="organization" initial={[orgStaff]} />);
    const chip = within(
      screen.getByRole("list", { name: "Selected organizations" }),
    ).getByRole("button", { name: /^Org Staff Org/ });
    // The roster loads only when asked for.
    expect(mocks.listOrganizationMembers).not.toHaveBeenCalled();

    // A tap or Enter both arrive as a click.
    fireEvent.click(chip);
    const roster = await screen.findByRole("region", {
      name: "Members of Staff Org",
    });
    await waitFor(() => expect(roster).toBe(document.activeElement));
    await waitFor(() =>
      expect(roster.textContent).toContain("member@example.com"),
    );
    expect(mocks.listOrganizationMembers).toHaveBeenCalledWith("org-staff");
    // The roster stops at 200 members and says so.
    expect(
      screen.getByRole("dialog", { name: "Members of Staff Org (1+)" }),
    ).toBeTruthy();

    // It stays open until dismissed.
    fireEvent.keyDown(roster, { key: "Escape" });
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: /Members of/ })).toBeNull(),
    );
  });

  it.each([
    ["organization", "Organizations"],
    ["project", "Projects"],
  ] as const)(
    "does not label a previous %s search as the live-key list",
    async (scope, plural) => {
      const browse = deferBrowse();
      browse.searchReturns("idle", [{ ...orgIdle }]);
      await renderWithApp(<Harness scope={scope} />);
      fireEvent.click(screen.getByRole("combobox", { name: `Add ${scope}s` }));

      await searchFor(scope, "idle");
      expect(
        await screen.findByRole("option", { name: /0 live keys/ }),
      ).toBeTruthy();

      // Clearing the box shows the search result while the browse list loads.
      await searchFor(scope, "");
      expect(screen.getByRole("option", { name: /0 live keys/ })).toBeTruthy();
      expect(screen.getByText(plural, { exact: true })).toBeTruthy();
      expect(screen.queryByText(/with live keys/)).toBeNull();
      expect(screen.getByText("Loading...")).toBeTruthy();

      await browse.resolveLatest([orgStaff]);
      expect(await screen.findByText(`${plural} with live keys`)).toBeTruthy();
      expect(screen.getByRole("option", { name: /2 live keys/ })).toBeTruthy();
      expect(screen.queryByText("Loading...")).toBeNull();
    },
  );

  it("waits for the browse list before saying nothing has live keys", async () => {
    const browse = deferBrowse();
    await renderWithApp(<Harness scope="organization" />);
    fireEvent.click(
      screen.getByRole("combobox", { name: "Add organizations" }),
    );

    await searchFor("organization", "missing");
    expect(await screen.findByText("No organizations match.")).toBeTruthy();

    await searchFor("organization", "");
    expect(screen.queryByText(/No organizations have live keys/)).toBeNull();
    expect(screen.queryByText("No organizations match.")).toBeNull();
    expect(screen.getByText("Loading...")).toBeTruthy();

    await browse.resolveLatest([orgStaff]);
    expect(
      await screen.findByText("Organizations with live keys"),
    ).toBeTruthy();

    await searchFor("organization", "missing");
    await searchFor("organization", "");
    await browse.resolveLatest([]);
    expect(
      await screen.findByText(
        "No organizations have live keys. Type to search them all.",
      ),
    ).toBeTruthy();
  });
});
