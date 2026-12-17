import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({ isPending: true }));

vi.mock("@/routes", () => ({
  useOrgRoutes: () => ({
    dataEncryption: { keyDetail: { goTo: vi.fn() } },
  }),
}));
vi.mock("../CredentialSelect", () => ({
  CredentialSelect: () => null,
}));
vi.mock("@gram/client/react-query/createOrgEncryptionGcpKey", () => ({
  useCreateOrgEncryptionGcpKeyMutation: () => ({
    isPending: state.isPending,
    error: null,
    mutate: vi.fn(),
    reset: vi.fn(),
  }),
}));

import { CreateDataEncryptionKeySheet } from "./CreateDataEncryptionKeySheet";

afterEach(cleanup);

function renderSheet(onOpenChange: (open: boolean) => void) {
  const client = new QueryClient();
  render(
    <QueryClientProvider client={client}>
      <CreateDataEncryptionKeySheet
        open
        onOpenChange={onOpenChange}
        isCurrentOrganization={() => true}
      />
    </QueryClientProvider>,
  );
}

it("cannot be dismissed while a registration is in flight", () => {
  state.isPending = true;
  const onOpenChange = vi.fn<(open: boolean) => void>();
  renderSheet(onOpenChange);

  fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
  expect(onOpenChange).not.toHaveBeenCalledWith(false);
});

it("can be dismissed when nothing is in flight", () => {
  state.isPending = false;
  const onOpenChange = vi.fn<(open: boolean) => void>();
  renderSheet(onOpenChange);

  fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
  expect(onOpenChange).toHaveBeenCalledWith(false);
});

it("names its fields for assistive technology", () => {
  state.isPending = false;
  renderSheet(vi.fn<(open: boolean) => void>());

  expect(screen.getByRole("textbox", { name: "Name" })).toBeTruthy();
  expect(screen.getByRole("textbox", { name: "Resource name" })).toBeTruthy();
});
