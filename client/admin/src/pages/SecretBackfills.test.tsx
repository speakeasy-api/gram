import {
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { AdminSecretBackfillOrganization } from "@gram/admin-client/models/components/adminsecretbackfillorganization";
import type { AdminSecretBackfills } from "@gram/admin-client/models/components/adminsecretbackfills";

import { SecretBackfillsPage } from "./SecretBackfills";
import { renderWithApp } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  getSecretBackfills: vi.fn(),
  runMarketplaceTokenBackfill: vi.fn(),
  runRunnerKeyOrganizationBackfill: vi.fn(),
  getRiskResultsPlaintextCleanup: vi.fn(),
  runRiskResultsPlaintextCleanup: vi.fn(),
}));

vi.mock("@/lib/gramAdminClient", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminClient")>();
  return {
    ...actual,
    secretBackfillsQuery: () => ({
      ...actual.secretBackfillsQuery(),
      queryFn: () => mocks.getSecretBackfills(),
    }),
    runMarketplaceTokenBackfill: mocks.runMarketplaceTokenBackfill,
    runRunnerKeyOrganizationBackfill: mocks.runRunnerKeyOrganizationBackfill,
    riskResultsPlaintextCleanupQuery: () => ({
      ...actual.riskResultsPlaintextCleanupQuery(),
      queryFn: () => mocks.getRiskResultsPlaintextCleanup(),
    }),
    runRiskResultsPlaintextCleanup: mocks.runRiskResultsPlaintextCleanup,
  };
});

const tokensLeft: AdminSecretBackfillOrganization = {
  organizationId: "org-tokens",
  name: "Tokens Org",
  slug: "tokens-org",
  legacyTokens: 2,
  unattributedConnections: 1,
  pendingRunnerKeys: 0,
};

const runnerKeysLeft: AdminSecretBackfillOrganization = {
  organizationId: "org-runner-keys",
  name: "Runner Keys Org",
  slug: "runner-keys-org",
  legacyTokens: 0,
  unattributedConnections: 0,
  pendingRunnerKeys: 3,
};

function backfills(
  organizations: AdminSecretBackfillOrganization[],
): AdminSecretBackfills {
  const total = (pick: (o: AdminSecretBackfillOrganization) => number) =>
    organizations.reduce((sum, o) => sum + pick(o), 0);
  return {
    marketplaceTokens: {
      attributed: 0,
      moved: 0,
      skipped: 0,
      needsOrganizationKey: 0,
      unattributed: total((o) => o.unattributedConnections),
      legacy: total((o) => o.legacyTokens),
      hashed: 0,
      missingOrganization: 0,
    },
    runnerKeyOrganizations: {
      filled: 0,
      pending: total((o) => o.pendingRunnerKeys),
      missingOrganization: 0,
    },
    organizations,
    platformKeyFingerprint: "fingerprint-fixture",
  };
}

function row(name: string): HTMLElement {
  const link = screen.getByRole("link", { name });
  const tableRow = link.closest("tr");
  if (!tableRow) throw new Error(`no row for ${name}`);
  return tableRow;
}

async function confirmApply() {
  const dialog = await screen.findByRole("dialog");
  fireEvent.click(within(dialog).getByRole("button", { name: "Apply" }));
  return dialog;
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.getSecretBackfills.mockResolvedValue(
    backfills([runnerKeysLeft, tokensLeft]),
  );
  mocks.runMarketplaceTokenBackfill.mockResolvedValue({
    attributed: 1,
    moved: 2,
    skipped: 0,
    needsOrganizationKey: 0,
    unattributed: 0,
    legacy: 0,
    hashed: 2,
    missingOrganization: 0,
  });
  mocks.runRunnerKeyOrganizationBackfill.mockResolvedValue({
    filled: 3,
    pending: 0,
    missingOrganization: 0,
  });
  mocks.getRiskResultsPlaintextCleanup.mockResolvedValue({
    plaintext: 4,
    shadowMcpLocations: 2,
    accountEmails: 1,
  });
  mocks.runRiskResultsPlaintextCleanup
    .mockResolvedValueOnce({ scanned: 1000, scrubbed: 4, nextAfterId: "id-1" })
    .mockResolvedValueOnce({ scanned: 500, scrubbed: 2 });
});
afterEach(cleanup);

describe("Secret backfills by organization", () => {
  it("lists each organization with only the applies it has work for", async () => {
    await renderWithApp(<SecretBackfillsPage />);
    await screen.findByRole("link", { name: "Tokens Org" });

    const tokens = within(row("Tokens Org"));
    expect(
      tokens.getByRole("button", { name: "Apply tokens" }),
    ).not.toHaveProperty("disabled", true);
    expect(
      tokens.getByRole("button", { name: "Apply runner keys" }),
    ).toHaveProperty("disabled", true);

    const runnerKeys = within(row("Runner Keys Org"));
    expect(
      runnerKeys.getByRole("button", { name: "Apply tokens" }),
    ).toHaveProperty("disabled", true);
    expect(
      runnerKeys.getByRole("button", { name: "Apply runner keys" }),
    ).not.toHaveProperty("disabled", true);
  });

  it("applies the marketplace token backfill to one organization", async () => {
    await renderWithApp(<SecretBackfillsPage />);
    await screen.findByRole("link", { name: "Tokens Org" });

    mocks.getSecretBackfills.mockResolvedValue(backfills([runnerKeysLeft]));
    fireEvent.click(
      within(row("Tokens Org")).getByRole("button", { name: "Apply tokens" }),
    );
    const dialog = await confirmApply();
    expect(within(dialog).getByText(/to Tokens Org\?/)).toBeTruthy();

    await waitFor(() =>
      expect(mocks.runMarketplaceTokenBackfill).toHaveBeenCalledWith(
        "fingerprint-fixture",
        "org-tokens",
      ),
    );
    await waitFor(() =>
      expect(screen.queryByRole("link", { name: "Tokens Org" })).toBeNull(),
    );
    expect(
      screen.getByText(/Last run: Tokens Org: Moved 2 tokens/),
    ).toBeTruthy();
  });

  it("applies the runner key backfill to one organization", async () => {
    await renderWithApp(<SecretBackfillsPage />);
    await screen.findByRole("link", { name: "Runner Keys Org" });

    fireEvent.click(
      within(row("Runner Keys Org")).getByRole("button", {
        name: "Apply runner keys",
      }),
    );
    await confirmApply();

    await waitFor(() =>
      expect(mocks.runRunnerKeyOrganizationBackfill).toHaveBeenCalledWith(
        "org-runner-keys",
      ),
    );
  });

  it("applies to every organization from a card", async () => {
    await renderWithApp(<SecretBackfillsPage />);
    await screen.findByRole("link", { name: "Tokens Org" });

    const [marketplace] = screen.getAllByRole("button", {
      name: "Apply to all organizations",
    });
    if (!marketplace) throw new Error("no apply-to-all button");
    fireEvent.click(marketplace);
    const dialog = await confirmApply();
    expect(within(dialog).getByText(/to every organization\?/)).toBeTruthy();

    await waitFor(() =>
      expect(mocks.runMarketplaceTokenBackfill).toHaveBeenCalledWith(
        "fingerprint-fixture",
        undefined,
      ),
    );
  });

  it("filters organizations by name, slug or ID", async () => {
    await renderWithApp(<SecretBackfillsPage />);
    await screen.findByRole("link", { name: "Tokens Org" });

    const filterBox = screen.getByLabelText("Filter organizations");

    fireEvent.change(filterBox, { target: { value: "tokens org" } });
    expect(screen.getByRole("link", { name: "Tokens Org" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Runner Keys Org" })).toBeNull();

    fireEvent.change(filterBox, { target: { value: "runner-keys-org" } });
    expect(screen.queryByRole("link", { name: "Tokens Org" })).toBeNull();
    expect(screen.getByRole("link", { name: "Runner Keys Org" })).toBeTruthy();

    fireEvent.change(filterBox, { target: { value: "org-tokens" } });
    expect(screen.getByRole("link", { name: "Tokens Org" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Runner Keys Org" })).toBeNull();
  });

  it("asks for a look when only connections that can't get an organization are left", async () => {
    mocks.getSecretBackfills.mockResolvedValue({
      ...backfills([]),
      marketplaceTokens: {
        ...backfills([]).marketplaceTokens,
        missingOrganization: 2,
      },
    });
    await renderWithApp(<SecretBackfillsPage />);

    expect(await screen.findAllByText("Needs a look")).toHaveLength(1);
    expect(
      screen.getByText(/2 connections belong to a project whose organization/),
    ).toBeTruthy();
    const [marketplace] = screen.getAllByRole("button", {
      name: "Nothing to apply",
    });
    expect(marketplace).toHaveProperty("disabled", true);
  });
});

describe("Risk results plaintext cleanup", () => {
  async function riskCard(): Promise<HTMLElement> {
    const card = (
      await screen.findByText("Findings with matched text")
    ).closest("section");
    if (!card) throw new Error("no risk results card");
    return card;
  }

  it("keeps calling until the walk ends, then shows the new counts", async () => {
    await renderWithApp(<SecretBackfillsPage />);
    const card = await riskCard();
    expect(within(card).getByText("4")).toBeTruthy();

    mocks.getRiskResultsPlaintextCleanup.mockResolvedValue({
      plaintext: 0,
      shadowMcpLocations: 0,
      accountEmails: 0,
    });
    fireEvent.click(
      within(card).getByRole("button", { name: "Apply to all findings" }),
    );
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText(/There is no undo/)).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() =>
      expect(mocks.runRiskResultsPlaintextCleanup).toHaveBeenCalledTimes(2),
    );
    expect(mocks.runRiskResultsPlaintextCleanup).toHaveBeenNthCalledWith(
      1,
      undefined,
    );
    expect(mocks.runRiskResultsPlaintextCleanup).toHaveBeenNthCalledWith(
      2,
      "id-1",
    );
    expect(
      await screen.findByText(
        /Last run: Updated 6 findings of 1,500 findings read/,
      ),
    ).toBeTruthy();
    await waitFor(() =>
      expect(
        within(card).getByRole("button", { name: "Nothing to apply" }),
      ).toHaveProperty("disabled", true),
    );
  });

  it("continues from where a failed call stopped", async () => {
    mocks.runRiskResultsPlaintextCleanup
      .mockReset()
      .mockResolvedValueOnce({
        scanned: 1000,
        scrubbed: 4,
        nextAfterId: "id-1",
      })
      .mockRejectedValueOnce(new Error("timed out"))
      .mockResolvedValueOnce({ scanned: 500, scrubbed: 2 });
    await renderWithApp(<SecretBackfillsPage />);
    const card = await riskCard();

    fireEvent.click(
      within(card).getByRole("button", { name: "Apply to all findings" }),
    );
    fireEvent.click(
      within(await screen.findByRole("dialog")).getByRole("button", {
        name: "Delete",
      }),
    );
    expect(
      await screen.findByText(/Last run: Stopped. Confirmed before it stopped/),
    ).toBeTruthy();

    fireEvent.click(
      await within(card).findByRole("button", { name: "Continue cleanup" }),
    );
    fireEvent.click(
      within(await screen.findByRole("dialog")).getByRole("button", {
        name: "Delete",
      }),
    );
    await waitFor(() =>
      expect(mocks.runRiskResultsPlaintextCleanup).toHaveBeenNthCalledWith(
        3,
        "id-1",
      ),
    );
  });

  it("shows the card even when the other previews fail", async () => {
    mocks.getSecretBackfills.mockRejectedValue(new Error("other preview"));
    await renderWithApp(<SecretBackfillsPage />);
    const card = await riskCard();
    expect(
      within(card).getByRole("button", { name: "Apply to all findings" }),
    ).toBeTruthy();
  });

  it("stops calling once the page is left", async () => {
    let resolveFirst: (value: unknown) => void = () => {};
    mocks.runRiskResultsPlaintextCleanup.mockReset().mockReturnValueOnce(
      new Promise((resolve) => {
        resolveFirst = resolve;
      }),
    );
    await renderWithApp(<SecretBackfillsPage />);
    fireEvent.click(
      await screen.findByRole("button", { name: "Apply to all findings" }),
    );
    fireEvent.click(
      within(await screen.findByRole("dialog")).getByRole("button", {
        name: "Delete",
      }),
    );
    await waitFor(() =>
      expect(mocks.runRiskResultsPlaintextCleanup).toHaveBeenCalledTimes(1),
    );

    cleanup();
    resolveFirst({ scanned: 1000, scrubbed: 4, nextAfterId: "id-1" });
    await new Promise((resolve) => {
      setTimeout(resolve, 0);
    });
    expect(mocks.runRiskResultsPlaintextCleanup).toHaveBeenCalledTimes(1);
  });

  it("stops calling when the page is left as a call settles", async () => {
    let resolveFirst: (value: unknown) => void = () => {};
    mocks.runRiskResultsPlaintextCleanup.mockReset().mockReturnValueOnce(
      new Promise((resolve) => {
        resolveFirst = resolve;
      }),
    );
    await renderWithApp(<SecretBackfillsPage />);
    fireEvent.click(
      await screen.findByRole("button", { name: "Apply to all findings" }),
    );
    fireEvent.click(
      within(await screen.findByRole("dialog")).getByRole("button", {
        name: "Delete",
      }),
    );
    await waitFor(() =>
      expect(mocks.runRiskResultsPlaintextCleanup).toHaveBeenCalledTimes(1),
    );

    resolveFirst({ scanned: 1000, scrubbed: 4, nextAfterId: "id-1" });
    cleanup();
    await new Promise((resolve) => {
      setTimeout(resolve, 0);
    });
    expect(mocks.runRiskResultsPlaintextCleanup).toHaveBeenCalledTimes(1);
  });

  it("does not recount findings after another backfill", async () => {
    await renderWithApp(<SecretBackfillsPage />);
    await screen.findByRole("link", { name: "Runner Keys Org" });
    await riskCard();
    expect(mocks.getRiskResultsPlaintextCleanup).toHaveBeenCalledTimes(1);

    fireEvent.click(
      within(row("Runner Keys Org")).getByRole("button", {
        name: "Apply runner keys",
      }),
    );
    await confirmApply();
    await waitFor(() =>
      expect(mocks.getSecretBackfills).toHaveBeenCalledTimes(2),
    );
    expect(mocks.getRiskResultsPlaintextCleanup).toHaveBeenCalledTimes(1);
  });

  it("writes nothing without confirmation", async () => {
    await renderWithApp(<SecretBackfillsPage />);
    fireEvent.click(
      await screen.findByRole("button", { name: "Apply to all findings" }),
    );
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(mocks.runRiskResultsPlaintextCleanup).not.toHaveBeenCalled();
  });
});
