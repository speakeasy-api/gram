import { cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AdminDcrAdmissionChange } from "@gram/admin-client/models/components/admindcradmissionchange";
import type { AdminDcrUsageIssuer } from "@gram/admin-client/models/components/admindcrusageissuer";
import type { AdminDcrUsageReport } from "@gram/admin-client/models/components/admindcrusagereport";

import type { DcrAdmissionChangeRequest } from "@/lib/gramAdminClient";
import { ClientRegistration } from "@/pages/organization/ClientRegistration";
import { anOrganization } from "@/test/fixtures";
import { renderWithApp } from "@/test/harness";

const mocks = vi.hoisted(() => ({
  usage: vi.fn(),
  preview: vi.fn(),
  set: vi.fn(),
}));

vi.mock("@/lib/gramAdminClient", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/lib/gramAdminClient")>();
  return {
    ...actual,
    organizationDcrUsageQuery: (organizationID: string) => ({
      queryKey: [...actual.organizationDcrUsageKeyPrefix, organizationID],
      queryFn: () => mocks.usage(organizationID),
      retry: false,
    }),
    dcrAdmissionPreviewQuery: (request: DcrAdmissionChangeRequest) => ({
      queryKey: ["test", "dcrPreview", request],
      queryFn: () => mocks.preview(request),
      retry: false,
    }),
    setDcrAdmissionMode: mocks.set,
  };
});

const ORG = anOrganization();
const ISSUER_ID = "00000000-0000-4000-8000-000000000001";

function counts(dcr: number): AdminDcrUsageIssuer["clients"] {
  return { dcr, operator: 0, cimd: 0, firstParty: 0 };
}

function anIssuer(
  overrides: Partial<AdminDcrUsageIssuer> = {},
): AdminDcrUsageIssuer {
  return {
    id: ISSUER_ID,
    slug: "mcp",
    owner: "project",
    projectId: "00000000-0000-4000-8000-000000000002",
    projectName: "Default",
    dcrMode: "enabled",
    dcrModeUnrecognized: false,
    cimdMode: "disabled",
    cimdModeStored: "disabled",
    cimdModeUnrecognized: false,
    customCimdClientCount: 0,
    clients: counts(2),
    activeClients: counts(1),
    dcrRegistrationsInWindow: 1,
    clientGroups: [
      {
        kind: "dcr",
        name: "Example Agent",
        clients: 2,
        activeClients: 1,
        cimdCoverage: "not_in_catalog",
        productId: "example",
      },
    ],
    clientGroupsTruncated: false,
    warnings: ["cimd_disabled"],
    ...overrides,
  };
}

function aReport(issuers: AdminDcrUsageIssuer[]): AdminDcrUsageReport {
  return {
    organizationId: ORG.id,
    generatedAt: new Date("2026-12-14T00:00:00Z"),
    windowStart: new Date("2026-11-14T00:00:00Z"),
    issuers,
    issuersTruncated: false,
    clientsTruncated: false,
  };
}

function aPlan(changed: boolean): AdminDcrAdmissionChange {
  return {
    organizationId: ORG.id,
    dcrMode: "disabled",
    fingerprint: "fingerprint-1",
    issuers: [
      {
        id: ISSUER_ID,
        slug: "mcp",
        owner: "project",
        projectName: "Default",
        before: "enabled",
        after: "disabled",
        changed,
        warnings: ["cimd_disabled"],
      },
    ],
  };
}

beforeEach(() => {
  for (const mock of Object.values(mocks)) mock.mockReset();
});

afterEach(() => {
  cleanup();
});

describe("ClientRegistration", () => {
  it("shows each MCP sign-in's modes, activity and warnings", async () => {
    mocks.usage.mockResolvedValue(aReport([anIssuer()]));
    await renderWithApp(<ClientRegistration org={ORG} />);

    expect(await screen.findByText("mcp")).toBeTruthy();
    expect(screen.getByText("Project Default")).toBeTruthy();
    expect(screen.getByText("unset")).toBeTruthy();
    expect(screen.getByText("CIMD disabled")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Clients" }));
    expect(await screen.findByText("Example Agent")).toBeTruthy();
    expect(screen.getByText("Not in catalog")).toBeTruthy();
  });

  it("previews before disabling one MCP sign-in and sends the preview's fingerprint", async () => {
    mocks.usage.mockResolvedValue(aReport([anIssuer()]));
    mocks.preview.mockResolvedValue(aPlan(true));
    mocks.set.mockResolvedValue(aPlan(true));
    await renderWithApp(<ClientRegistration org={ORG} />);

    fireEvent.click(await screen.findByRole("button", { name: "Disable DCR" }));
    const dialog = await screen.findByRole("dialog");
    expect(mocks.preview).toHaveBeenCalledWith({
      organizationId: ORG.id,
      issuerId: ISSUER_ID,
      dcrMode: "disabled",
    });
    const confirm = await screen.findByRole("button", {
      name: "Disable DCR on 1 MCP sign-in",
    });
    expect(dialog.textContent).toContain("CIMD disabled");
    fireEvent.click(confirm);

    await waitFor(() =>
      expect(mocks.set).toHaveBeenCalledWith(
        { organizationId: ORG.id, issuerId: ISSUER_ID, dcrMode: "disabled" },
        "fingerprint-1",
      ),
    );
  });

  it("covers every MCP sign-in from the organization-wide action", async () => {
    mocks.usage.mockResolvedValue(aReport([anIssuer()]));
    mocks.preview.mockResolvedValue(aPlan(true));
    await renderWithApp(<ClientRegistration org={ORG} />);

    fireEvent.click(
      await screen.findByRole("button", { name: "Disable DCR everywhere" }),
    );
    await screen.findByRole("dialog");
    expect(mocks.preview).toHaveBeenCalledWith({
      organizationId: ORG.id,
      dcrMode: "disabled",
    });
  });

  it("offers nothing to apply when the preview changes nothing", async () => {
    mocks.usage.mockResolvedValue(aReport([anIssuer()]));
    mocks.preview.mockResolvedValue(aPlan(false));
    await renderWithApp(<ClientRegistration org={ORG} />);

    fireEvent.click(await screen.findByRole("button", { name: "Disable DCR" }));
    const button = await screen.findByRole<HTMLButtonElement>("button", {
      name: "Nothing to change",
    });
    expect(button.disabled).toBe(true);
    expect(mocks.set).not.toHaveBeenCalled();
  });

  it("says when the organization has no MCP sign-ins", async () => {
    mocks.usage.mockResolvedValue(aReport([]));
    await renderWithApp(<ClientRegistration org={ORG} />);

    expect(
      await screen.findByText("This organization has no MCP sign-ins."),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Disable DCR everywhere" }),
    ).toBeNull();
  });

  it("explains warnings in visible text", async () => {
    mocks.usage.mockResolvedValue(aReport([anIssuer()]));
    await renderWithApp(<ClientRegistration org={ORG} />);

    expect(
      await screen.findByText(
        /new MCP clients have no automatic way to register/,
      ),
    ).toBeTruthy();
  });

  it("tells MCP sign-ins of projects with the same name apart by slug", async () => {
    mocks.usage.mockResolvedValue(
      aReport([
        anIssuer({ projectSlug: "default" }),
        anIssuer({
          id: "00000000-0000-4000-8000-000000000003",
          projectId: "00000000-0000-4000-8000-000000000004",
          projectSlug: "default-2",
        }),
      ]),
    );
    await renderWithApp(<ClientRegistration org={ORG} />);

    expect(await screen.findByText("Project Default (default)")).toBeTruthy();
    expect(screen.getByText("Project Default (default-2)")).toBeTruthy();
  });

  it("disables organization-wide changes when the report is truncated", async () => {
    mocks.usage.mockResolvedValue({
      ...aReport([anIssuer()]),
      issuersTruncated: true,
    });
    await renderWithApp(<ClientRegistration org={ORG} />);

    const button = await screen.findByRole<HTMLButtonElement>("button", {
      name: "Disable DCR everywhere",
    });
    expect(button.disabled).toBe(true);
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name: "Disable DCR" })
        .disabled,
    ).toBe(false);
  });

  it("returns focus to the button that opened the preview", async () => {
    mocks.usage.mockResolvedValue(aReport([anIssuer()]));
    mocks.preview.mockResolvedValue(aPlan(true));
    await renderWithApp(<ClientRegistration org={ORG} />);

    const opener = await screen.findByRole("button", {
      name: "Disable DCR everywhere",
    });
    opener.focus();
    fireEvent.click(opener);
    await screen.findByRole("dialog");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(document.activeElement).toBe(opener));
  });

  it("offers nothing to confirm when the preview fails", async () => {
    mocks.usage.mockResolvedValue(aReport([anIssuer()]));
    mocks.preview.mockRejectedValue(new Error("preview failed"));
    await renderWithApp(<ClientRegistration org={ORG} />);

    fireEvent.click(await screen.findByRole("button", { name: "Disable DCR" }));
    await screen.findByText(/Unable to preview this change/);
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name: "Disable DCR" })
        .disabled,
    ).toBe(true);
  });

  it("reads the report again when applying fails", async () => {
    mocks.usage.mockResolvedValue(aReport([anIssuer()]));
    mocks.preview.mockResolvedValue(aPlan(true));
    mocks.set.mockRejectedValue(new Error("connection lost"));
    await renderWithApp(<ClientRegistration org={ORG} />);

    fireEvent.click(await screen.findByRole("button", { name: "Disable DCR" }));
    fireEvent.click(
      await screen.findByRole("button", {
        name: "Disable DCR on 1 MCP sign-in",
      }),
    );

    await screen.findByText("connection lost");
    await waitFor(() => expect(mocks.usage).toHaveBeenCalledTimes(2));
  });
});
