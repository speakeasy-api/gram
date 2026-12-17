import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  signing: {} as Record<string, unknown>,
  data: {} as Record<string, unknown>,
  entitlement: "enabled",
}));

vi.mock("@/routes", () => ({
  useOrgRoutes: () => ({
    encryptionKeys: {
      keyDetail: {
        href: (p: string, id: string) => `/encryption-keys/${p}/${id}`,
      },
    },
    dataEncryption: {
      keyDetail: {
        href: (p: string, id: string) => `/data-encryption/${p}/${id}`,
      },
    },
  }),
}));
vi.mock("@/hooks/useCustomerManagedKeysStatus", () => ({
  useCustomerManagedKeysStatus: () => state.entitlement,
  useCustomerManagedKeysRequestsAllowed: () =>
    state.entitlement === "enabled" || state.entitlement === "unknown",
}));
vi.mock("@/components/ui/SkeletonTable", () => ({
  SkeletonTable: ({ label }: { label: string }) => (
    <div role="status">{label}</div>
  ),
}));
vi.mock("@/components/ui/DotRow", () => ({
  DotRow: ({
    children,
    href,
    ariaLabel,
  }: {
    children: ReactNode;
    href: string;
    ariaLabel: string;
  }) => (
    <tr>
      <td>
        <a href={href} aria-label={ariaLabel} />
      </td>
      {children}
    </tr>
  ),
}));
vi.mock("@gram/client/react-query/listExternalKeys", () => ({
  useListExternalKeys: () => state.signing,
}));
vi.mock("@gram/client/react-query/orgEncryptionKeys", () => ({
  useOrgEncryptionKeys: () => state.data,
}));

import { KmsKeysTab } from "./KmsKeysTab";

afterEach(() => {
  cleanup();
  state.entitlement = "enabled";
});

const loaded = (keys: unknown[]) => ({
  data: { keys },
  isPending: false,
  isError: false,
  refetch: vi.fn(),
});

it("lists a data encryption key that uses the credential", () => {
  state.signing = loaded([]);
  state.data = loaded([
    {
      id: "data-1",
      name: "Production data key",
      provider: "gcp_kms",
      externalCredentialId: "credential-1",
      createdAt: new Date("2026-12-01T00:00:00Z"),
    },
  ]);
  render(<KmsKeysTab credentialId="credential-1" />);

  expect(screen.getByText("Production data key")).toBeTruthy();
  expect(screen.getByText("Data encryption")).toBeTruthy();
  expect(
    screen
      .getByRole("link", { name: "View encryption key Production data key" })
      .getAttribute("href"),
  ).toBe("/data-encryption/gcp/data-1");
  expect(
    screen.queryByText("No encryption keys use this credential."),
  ).toBeNull();
});

const pending = () => ({
  data: undefined,
  isPending: true,
  isError: false,
  refetch: vi.fn(),
});

const failed = () => ({
  data: undefined,
  isPending: false,
  isError: true,
  refetch: vi.fn(),
});

const key = (id: string, name: string) => ({
  id,
  name,
  provider: "gcp_kms",
  externalCredentialId: "credential-1",
  createdAt: new Date("2026-12-01T00:00:00Z"),
});

const emptyText = "No encryption keys use this credential.";

// The data key query is held back while the entitlement is loading, so it
// reads as pending in both cases.
it.each(["enabled", "loading"])(
  "waits for the data key list while the entitlement is %s",
  (entitlement) => {
    state.entitlement = entitlement;
    state.signing = loaded([]);
    state.data = pending();
    render(<KmsKeysTab credentialId="credential-1" />);

    expect(screen.getByRole("status").textContent).toBe("Loading KMS keys");
    expect(screen.queryByText(emptyText)).toBeNull();
  },
);

it("does not wait for data keys once the entitlement is known to be off", () => {
  state.entitlement = "disabled";
  state.signing = loaded([]);
  state.data = pending();
  render(<KmsKeysTab credentialId="credential-1" />);

  expect(screen.queryByRole("status")).toBeNull();
  expect(screen.getByText(emptyText)).toBeTruthy();
});

it("keeps signing keys visible when the data key list fails", () => {
  const signing = loaded([key("signing-1", "Signing key")]);
  const data = failed();
  state.signing = signing;
  state.data = data;
  render(<KmsKeysTab credentialId="credential-1" />);

  expect(
    screen.getByRole("link", { name: "View encryption key Signing key" }),
  ).toBeTruthy();
  fireEvent.click(
    screen.getByRole("button", { name: "Retry loading data encryption keys" }),
  );
  expect(data.refetch).toHaveBeenCalledOnce();
  expect(signing.refetch).not.toHaveBeenCalled();
});

it("keeps data encryption keys visible when the signing list fails", () => {
  state.signing = failed();
  state.data = loaded([key("data-1", "Production data key")]);
  render(<KmsKeysTab credentialId="credential-1" />);

  expect(
    screen.getByRole("link", {
      name: "View encryption key Production data key",
    }),
  ).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Retry loading signing keys" }),
  ).toBeTruthy();
});

it("does not claim no key uses the credential when a list fails", () => {
  state.signing = loaded([]);
  state.data = failed();
  render(<KmsKeysTab credentialId="credential-1" />);

  expect(screen.getByText("Couldn't load data encryption keys")).toBeTruthy();
  expect(screen.queryByText(emptyText)).toBeNull();
});

it("keeps loaded keys visible while the failed list is retried", () => {
  state.signing = loaded([key("signing-1", "Signing key")]);
  state.data = failed();
  const { rerender } = render(<KmsKeysTab credentialId="credential-1" />);

  // Refetching a failed query that has no data puts it back to pending.
  state.data = pending();
  rerender(<KmsKeysTab credentialId="credential-1" />);

  expect(
    screen.getByRole("link", { name: "View encryption key Signing key" }),
  ).toBeTruthy();
  expect(screen.getByRole("status").textContent).toBe("Loading more keys…");
});

it("ignores a refused data key request once the entitlement is off", () => {
  state.entitlement = "disabled";
  state.signing = loaded([]);
  state.data = failed();
  render(<KmsKeysTab credentialId="credential-1" />);

  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.getByText(emptyText)).toBeTruthy();
});
