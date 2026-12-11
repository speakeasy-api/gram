import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { WorkloadIssuer } from "@gram/client/models/components/workloadissuer.js";
import { afterEach, expect, it, vi } from "vitest";
import {
  AssertionReuseBadge,
  AssertionReuseField,
  WorkloadIssuerPolicyDialog,
} from "./WorkloadIssuerPolicy";
import { type TokenReuseControl, tokenReuseControl } from "./tokenReuse";
import type { CatalogEntry } from "./credentials/workloadCatalog";

const mocks = vi.hoisted(() => ({ update: vi.fn() }));
vi.mock("@gram/client/react-query/updateWorkloadIssuer.js", () => ({
  useUpdateWorkloadIssuerMutation: () => ({
    mutate: mocks.update,
    isPending: false,
  }),
}));

const reuseName = "Let a sign-in token be reused until it expires";

const issuer = {
  id: "issuer_example",
  name: "Example cluster",
  issuer: "https://cluster.example",
  tags: [],
  allowAssertionReuse: false,
} as unknown as WorkloadIssuer;

function setup(
  allowAssertionReuse = false,
  control: Exclude<TokenReuseControl, "none"> = "full",
  onOpenChange = vi.fn<(open: boolean) => void>(),
) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <WorkloadIssuerPolicyDialog
        issuer={{ ...issuer, allowAssertionReuse }}
        projectSlug="team"
        control={control}
        open
        onOpenChange={onOpenChange}
      />
    </QueryClientProvider>,
  );
  return { onOpenChange };
}
afterEach(() => {
  cleanup();
  mocks.update.mockReset();
});

it("saves an explicit opt-in for the exact issuer, in the project it was read from", () => {
  setup();
  expect(
    screen.getByRole("dialog", { name: "Token reuse for Example cluster" }),
  ).toBeTruthy();
  const checkbox = screen.getByRole("checkbox", {
    name: reuseName,
  }) as HTMLInputElement;
  expect(checkbox.checked).toBe(false);
  fireEvent.click(checkbox);
  expect(mocks.update).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  expect(mocks.update).toHaveBeenCalledWith({
    request: {
      gramProject: "team",
      updateWorkloadIssuerForm: { id: issuer.id, allowAssertionReuse: true },
    },
  });
});

it("loads the saved opt-in and explicitly sends false to restore single-use", () => {
  setup(true);
  const checkbox = screen.getByRole("checkbox", {
    name: reuseName,
  }) as HTMLInputElement;
  expect(checkbox.checked).toBe(true);
  fireEvent.click(checkbox);
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  expect(mocks.update).toHaveBeenCalledWith({
    request: {
      gramProject: "team",
      updateWorkloadIssuerForm: { id: issuer.id, allowAssertionReuse: false },
    },
  });
});

it("does not save a cancelled opt-in", () => {
  const { onOpenChange } = setup();
  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  expect(mocks.update).not.toHaveBeenCalled();
  expect(onOpenChange).toHaveBeenCalledWith(false);
});

it("lets a platform that never reuses tokens only turn reuse off", () => {
  setup(true, "clear-only");
  const checkbox = screen.getByRole("checkbox", {
    name: reuseName,
  }) as HTMLInputElement;
  expect(checkbox.disabled).toBe(false);
  fireEvent.click(checkbox);
  // Once off, it cannot be turned back on.
  expect(checkbox.checked).toBe(false);
  expect(checkbox.disabled).toBe(true);
  expect(screen.getByText(/can only be turned off/)).toBeTruthy();
});

it("says which tokens are single-use, when to turn it on, and that it is platform-wide", () => {
  render(
    <AssertionReuseField
      checked={false}
      onChange={vi.fn<(checked: boolean) => void>()}
    />,
  );
  expect(
    screen.getByText(/token that carries a unique ID signs in once/),
  ).toBeTruthy();
  expect(screen.getByText(/Tokens without one are unaffected/)).toBeTruthy();
  expect(screen.getByText(/Kubernetes service account tokens/)).toBeTruthy();
  expect(
    screen.getByText(/every agent this platform signs in as/),
  ).toBeTruthy();
  expect(screen.queryByText(/jti|uti/)).toBeNull();
});

it("marks only an issuer allowed to reuse tokens", () => {
  const { rerender } = render(<AssertionReuseBadge issuer={issuer} />);
  expect(screen.queryByText("Token reuse allowed")).toBeNull();
  rerender(
    <AssertionReuseBadge issuer={{ ...issuer, allowAssertionReuse: true }} />,
  );
  expect(screen.getByText("Token reuse allowed")).toBeTruthy();
});

it("decides the control from the issuer, not the setup flow", () => {
  const entries = [
    {
      key: "claude-tag",
      issuer: { value: "https://tag.example" },
      variables: [],
    },
  ] as unknown as CatalogEntry[];
  const catalog = { entries, isPending: false, isError: false };
  const runtime = {
    ...issuer,
    name: `kit-runtime-${"0".repeat(32)}`,
    tags: ["kit-runtime"],
  } as WorkloadIssuer;
  const tag = { ...issuer, issuer: "https://tag.example" } as WorkloadIssuer;
  expect(tokenReuseControl(issuer, catalog)).toBe("full");
  // Speakeasy's runtime needs reuse, whatever the flag currently says.
  expect(tokenReuseControl(runtime, catalog)).toBe("none");
  expect(
    tokenReuseControl({ ...runtime, allowAssertionReuse: true }, catalog),
  ).toBe("none");
  // Claude Tag never needs reuse: nothing to offer, but an opt-in can be cleared.
  expect(tokenReuseControl(tag, catalog)).toBe("none");
  expect(
    tokenReuseControl({ ...tag, allowAssertionReuse: true }, catalog),
  ).toBe("clear-only");
});

it("offers no new opt-in while the catalog cannot say which issuer is Claude Tag", () => {
  for (const state of [
    { isPending: true, isError: false },
    { isPending: false, isError: true },
  ]) {
    const catalog = { entries: [], ...state };
    expect(tokenReuseControl(issuer, catalog)).toBe("none");
    expect(
      tokenReuseControl({ ...issuer, allowAssertionReuse: true }, catalog),
    ).toBe("clear-only");
  }
});
