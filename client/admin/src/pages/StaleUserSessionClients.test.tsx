import {
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { AdminStaleUserSessionClients } from "@gram/admin-client/models/components/adminstaleusersessionclients";

import { StaleUserSessionClientsPage } from "./StaleUserSessionClients";
import { renderWithApp } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  getStaleUserSessionClients: vi.fn(),
  revokeStaleUserSessionClients: vi.fn(),
}));

vi.mock("@/lib/gramAdminClient", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminClient")>();
  return {
    ...actual,
    staleUserSessionClientsQuery: (idleDays: number) => ({
      ...actual.staleUserSessionClientsQuery(idleDays),
      queryFn: () => mocks.getStaleUserSessionClients(idleDays),
    }),
    revokeStaleUserSessionClients: mocks.revokeStaleUserSessionClients,
  };
});

const cutoff = new Date("2026-01-01T00:00:00Z");

function preview(
  revocable: number,
  platformGlobal = 0,
): AdminStaleUserSessionClients {
  return {
    cutoff,
    idleDays: 30,
    revocable,
    fingerprint: "fingerprint-fixture",
    organizationCount: revocable === 0 ? 0 : 1,
    platformGlobal,
    neverUsed: revocable,
    usedBeforeCutoff: 0,
    skippedWorkload: 1,
    skippedMetadataDocument: 2,
    skippedLiveRefresh: 3,
    organizations:
      revocable === 0
        ? []
        : [
            {
              organizationId: "org-fixture",
              name: "Fixture Org",
              slug: "fixture-org",
              revocable,
            },
          ],
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.getStaleUserSessionClients.mockResolvedValue(preview(5));
  mocks.revokeStaleUserSessionClients.mockResolvedValue({
    revokedClients: 5,
    closedSessions: 1,
  });
});
afterEach(cleanup);

describe("Stale session clients", () => {
  it("shows the preview counts and the organizations", async () => {
    await renderWithApp(<StaleUserSessionClientsPage />);

    expect(await screen.findByText("5 clients to revoke")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Fixture Org" })).toBeTruthy();
    expect(mocks.getStaleUserSessionClients).toHaveBeenCalledWith(30);
  });

  it("revokes with the previewed cutoff and count after confirmation", async () => {
    await renderWithApp(<StaleUserSessionClientsPage />);

    fireEvent.click(
      await screen.findByRole("button", { name: "Revoke 5 clients" }),
    );
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Revoke" }));

    await waitFor(() =>
      expect(mocks.revokeStaleUserSessionClients).toHaveBeenCalledWith(
        cutoff,
        5,
        "fingerprint-fixture",
      ),
    );
    expect(
      await screen.findByText(
        "Last run: Revoked 5 clients and closed 1 session.",
      ),
    ).toBeTruthy();
  });

  it("names platform-wide clients apart from organizations in the confirmation", async () => {
    mocks.getStaleUserSessionClients.mockResolvedValue(preview(5, 2));
    await renderWithApp(<StaleUserSessionClientsPage />);

    fireEvent.click(
      await screen.findByRole("button", { name: "Revoke 5 clients" }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(
      within(dialog).getByText(
        /across 1 organization plus 2 platform-wide clients,/,
      ),
    ).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  });

  it("does nothing when the confirmation is cancelled", async () => {
    await renderWithApp(<StaleUserSessionClientsPage />);

    fireEvent.click(
      await screen.findByRole("button", { name: "Revoke 5 clients" }),
    );
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(mocks.revokeStaleUserSessionClients).not.toHaveBeenCalled();
  });

  it("disables the revoke when nothing is stale", async () => {
    mocks.getStaleUserSessionClients.mockResolvedValue(preview(0));
    await renderWithApp(<StaleUserSessionClientsPage />);

    const button = await screen.findByRole("button", {
      name: "Nothing to revoke",
    });
    expect((button as HTMLButtonElement).disabled).toBe(true);
  });

  it("previews another idle period", async () => {
    await renderWithApp(<StaleUserSessionClientsPage />);
    await screen.findByText("5 clients to revoke");

    fireEvent.change(screen.getByLabelText("Idle days"), {
      target: { value: "90" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));

    await waitFor(() =>
      expect(mocks.getStaleUserSessionClients).toHaveBeenCalledWith(90),
    );
  });
});
