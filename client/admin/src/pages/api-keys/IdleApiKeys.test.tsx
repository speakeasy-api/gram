import {
  cleanup,
  fireEvent,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { QueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { AdminIdleAPIKeyRevocationPreview } from "@gram/admin-client/models/components/adminidleapikeyrevocationpreview";
import type { AdminIdleAPIKeyRevocationRun } from "@gram/admin-client/models/components/adminidleapikeyrevocationrun";

import { IdleApiKeysPage } from "./IdleApiKeys";
import { IdleRevocationRunProvider } from "./IdleRevocationRunProvider";
import { renderWithApp } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  previewIdleApiKeyRevocation: vi.fn(),
  runIdleApiKeyRevocation: vi.fn(),
}));

vi.mock("@/lib/gramAdminClient", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminClient")>();
  return {
    ...actual,
    idleApiKeyRevocationPreviewQuery: () => ({
      ...actual.idleApiKeyRevocationPreviewQuery(),
      queryFn: () => mocks.previewIdleApiKeyRevocation(),
    }),
    runIdleApiKeyRevocation: mocks.runIdleApiKeyRevocation,
  };
});

const preview: AdminIdleAPIKeyRevocationPreview = {
  asOf: new Date("2026-03-06T12:34:56Z"),
  idleKeys: 3,
  truncated: false,
  organizations: [
    {
      id: "org-enforced",
      slug: "enforced-org",
      name: "Enforced Org",
      accountType: "free",
      internal: false,
      enforced: true,
      idleKeys: 2,
      keys: [
        {
          id: "key-never-used",
          name: "never used key",
          keyPrefix: "gram_live_aaa",
          createdAt: new Date("2026-01-02T00:00:00Z"),
        },
        {
          id: "key-stale",
          name: "stale key",
          keyPrefix: "gram_live_bbb",
          createdAt: new Date("2026-01-03T00:00:00Z"),
          lastUsedAt: new Date("2026-02-04T00:00:00Z"),
        },
      ],
    },
    {
      id: "org-dry-run",
      slug: "dry-run-org",
      name: "Dry Run Org",
      accountType: "pro",
      internal: false,
      enforced: false,
      idleKeys: 1,
      keys: [
        {
          id: "key-paid",
          name: "paid key",
          keyPrefix: "gram_live_ccc",
          createdAt: new Date("2026-01-05T00:00:00Z"),
        },
      ],
    },
  ],
};

const run: AdminIdleAPIKeyRevocationRun = {
  revoked: 1,
  loggedOnly: 2,
  outOfTime: true,
  stoppedOnError: false,
  revokedKeys: [
    {
      organizationId: "org-enforced",
      organizationSlug: "enforced-org",
      organizationName: "Enforced Org",
      id: "key-revoked",
      name: "stale-deploy",
      keyPrefix: "gram_live_stale",
      createdAt: new Date("2026-01-02T00:00:00Z"),
    },
  ],
};

// Holds the run in a provider above the page, as the admin layout does, and
// can unmount the page as leaving it for another tab or page would.
function Shown() {
  const [shown, setShown] = useState(true);
  return (
    <>
      <button type="button" onClick={() => setShown((s) => !s)}>
        Leave page
      </button>
      {shown && <IdleApiKeysPage />}
    </>
  );
}

function Page() {
  return (
    <IdleRevocationRunProvider>
      <Shown />
    </IdleRevocationRunProvider>
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.previewIdleApiKeyRevocation.mockResolvedValue(preview);
  mocks.runIdleApiKeyRevocation.mockResolvedValue(run);
});
afterEach(cleanup);

describe("Idle API keys", () => {
  it("runs no dry run until asked", async () => {
    await renderWithApp(<Page />);
    expect(
      screen.getByText(/Run a dry run to see a snapshot of idle keys/),
    ).toBeTruthy();
    expect(mocks.previewIdleApiKeyRevocation).not.toHaveBeenCalled();
  });

  it("lists the keys a run would act on, by organization", async () => {
    await renderWithApp(<Page />);
    fireEvent.click(screen.getByRole("button", { name: "Dry run" }));

    await screen.findByText("Enforced Org");
    expect(
      screen.getByText(
        /3 idle keys in 2 organizations\. Of these, 2 keys are in organizations whose kill switch is off\./,
      ),
    ).toBeTruthy();
    expect(screen.getByText("Kill switch off")).toBeTruthy();
    expect(
      screen.getByText("Logs only: kill switch on or unreadable"),
    ).toBeTruthy();
    expect(screen.getByText(/Snapshot from 12:34:56 UTC\./)).toBeTruthy();
    expect(screen.getByText("stale key")).toBeTruthy();
    expect(screen.getByText("2026-02-04")).toBeTruthy();
    expect(screen.getAllByText("Never")).toHaveLength(2);
  });

  it("shows no dry run from an earlier visit", async () => {
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    await renderWithApp(<Page />, { queryClient });
    fireEvent.click(screen.getByRole("button", { name: "Dry run" }));
    await screen.findByRole("button", { name: "Download JSON" });
    cleanup();

    await renderWithApp(<Page />, { queryClient });
    expect(screen.queryByRole("button", { name: "Download JSON" })).toBeNull();
    expect(
      screen.getByText(/Run a dry run to see a snapshot of idle keys/),
    ).toBeTruthy();
  });

  it("hides the previous dry run while a new one loads", async () => {
    await renderWithApp(<Page />);
    fireEvent.click(screen.getByRole("button", { name: "Dry run" }));
    await screen.findByRole("button", { name: "Download JSON" });

    let resolve: (value: AdminIdleAPIKeyRevocationPreview) => void = () => {};
    mocks.previewIdleApiKeyRevocation.mockReturnValue(
      new Promise((r) => {
        resolve = r;
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Dry run" }));
    await waitFor(() =>
      expect(
        screen.queryByRole("button", { name: "Download JSON" }),
      ).toBeNull(),
    );

    resolve(preview);
    await screen.findByRole("button", { name: "Download JSON" });
  });

  it("runs after the operator confirms and lists the revoked keys", async () => {
    await renderWithApp(<Page />);
    fireEvent.click(screen.getByRole("button", { name: "Run now" }));

    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toMatch(/lists every key it revokes/);
    expect(dialog.textContent).toMatch(/cannot be restored/);
    expect(dialog.textContent).toMatch(/stops after about two minutes/);
    expect(mocks.runIdleApiKeyRevocation).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Run now" }));

    await screen.findByText("stale-deploy");
    expect(mocks.runIdleApiKeyRevocation).toHaveBeenCalledTimes(1);
    expect(screen.getByText("gram_live_stale")).toBeTruthy();
    expect(screen.getByText(/Revoked 1 key\./)).toBeTruthy();
    expect(
      screen.getByText(/2 idle keys were counted but not revoked/),
    ).toBeTruthy();
    expect(screen.getByText(/eligible idle keys may remain/)).toBeTruthy();
    expect(screen.getByText(/Run again to continue/)).toBeTruthy();
  });

  it("keeps a running run and its report across leaving the page", async () => {
    let resolve: (value: AdminIdleAPIKeyRevocationRun) => void = () => {};
    mocks.runIdleApiKeyRevocation.mockReturnValue(
      new Promise((r) => {
        resolve = r;
      }),
    );
    await renderWithApp(<Page />);
    fireEvent.click(screen.getByRole("button", { name: "Run now" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Run now" }));
    await screen.findByText(/Running\./);

    fireEvent.click(screen.getByRole("button", { name: "Leave page" }));
    fireEvent.click(screen.getByRole("button", { name: "Leave page" }));
    expect(
      (screen.getByRole("button", { name: "Run now" }) as HTMLButtonElement)
        .disabled,
    ).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Leave page" }));
    resolve(run);
    fireEvent.click(screen.getByRole("button", { name: "Leave page" }));

    await screen.findByText("stale-deploy");
    expect(mocks.runIdleApiKeyRevocation).toHaveBeenCalledTimes(1);
  });

  it("says the outcome is unknown when a run returns no report", async () => {
    await renderWithApp(<Page />);
    fireEvent.click(screen.getByRole("button", { name: "Dry run" }));
    await screen.findByRole("button", { name: "Download JSON" });

    mocks.runIdleApiKeyRevocation.mockRejectedValue(new Error("network down"));
    fireEvent.click(screen.getByRole("button", { name: "Run now" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Run now" }));

    await screen.findByText(/The run returned no report: network down\./);
    expect(screen.getByText(/It may still have revoked keys/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Download JSON" })).toBeNull();
  });

  it("lists the keys a run revoked before it stopped on an error", async () => {
    mocks.runIdleApiKeyRevocation.mockResolvedValue({
      ...run,
      outOfTime: false,
      stoppedOnError: true,
    });
    await renderWithApp(<Page />);
    fireEvent.click(screen.getByRole("button", { name: "Run now" }));
    const dialog = await screen.findByRole("dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Run now" }));

    await screen.findByText("stale-deploy");
    expect(
      screen.getByText(/stopped on an error after revoking these keys/),
    ).toBeTruthy();
  });
});
