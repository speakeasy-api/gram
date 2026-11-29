import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ClientLockoutWarning } from "./ClientLockoutWarning";
import { locksOutNewClients } from "./client-lockout";

const permission = vi.hoisted(() => ({ canManage: true }));
vi.mock("./useCanManageIssuerClients", () => ({
  useCanManageIssuerClients: () => permission.canManage,
}));
vi.mock("./RegisterClientAction", () => ({
  RegisterClientAction: ({ issuerId }: { issuerId: string }) => (
    <button type="button">Register OAuth client for {issuerId}</button>
  ),
}));

afterEach(() => {
  cleanup();
  permission.canManage = true;
});

describe("locksOutNewClients", () => {
  it("is true only when client documents and self-registration are both off", () => {
    expect(locksOutNewClients("disabled", "disabled")).toBe(true);
    expect(locksOutNewClients("disabled", "enabled")).toBe(false);
    expect(locksOutNewClients("presets", "disabled")).toBe(false);
    expect(locksOutNewClients("open", "disabled")).toBe(false);
    expect(locksOutNewClients("disabled", undefined)).toBe(false);
  });
});

describe("ClientLockoutWarning", () => {
  it("renders nothing while self-registration is on", () => {
    const { container } = render(
      <ClientLockoutWarning
        issuerId="issuer_a"
        clientDocumentMode="disabled"
        selfRegistrationMode="enabled"
      />,
    );
    expect(container.innerHTML).toBe("");
  });

  it("warns, names assistants, and offers registering a client", () => {
    render(
      <ClientLockoutWarning
        issuerId="issuer_a"
        clientDocumentMode="disabled"
        selfRegistrationMode="disabled"
      />,
    );
    expect(
      screen.getByText("New MCP clients can't connect by themselves"),
    ).toBeTruthy();
    expect(screen.getByText(/assistants/)).toBeTruthy();
    expect(screen.getByText(/keep a client secret/)).toBeTruthy();
    expect(screen.getByText(/register it yourself/)).toBeTruthy();
    expect(
      screen.getByRole("button", {
        name: "Register OAuth client for issuer_a",
      }),
    ).toBeTruthy();
  });

  it("asks for an admin when the viewer cannot register clients", () => {
    permission.canManage = false;
    render(
      <ClientLockoutWarning
        issuerId="issuer_a"
        clientDocumentMode="disabled"
        selfRegistrationMode="disabled"
      />,
    );
    expect(screen.getByText(/ask an admin to register it/)).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
  });
});
