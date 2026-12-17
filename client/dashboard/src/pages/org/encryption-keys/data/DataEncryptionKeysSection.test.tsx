import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";

vi.mock("@/routes", () => ({
  useOrgRoutes: () => ({
    dataEncryption: { keyDetail: { href: () => "/data-encryption/gcp/key" } },
  }),
}));
vi.mock("@/hooks/useCustomerManagedKeysStatus", () => ({
  useCustomerManagedKeysRequestsAllowed: () => true,
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("./CreateDataEncryptionKeySheet", () => ({
  CreateDataEncryptionKeySheet: () => null,
}));
vi.mock("@gram/client/react-query/_context.js", () => ({
  useGramContext: () => ({}),
}));
vi.mock("@gram/client/react-query/orgEncryptionKeys", () => ({
  buildOrgEncryptionKeysQuery: () => ({
    queryKey: ["orgEncryptionKeys"],
    queryFn: async () => {
      throw new Error("unavailable");
    },
  }),
}));

import { DataEncryptionKeysSection } from "./DataEncryptionKeysSection";

afterEach(cleanup);

it("keeps registration available when the list fails to load", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <DataEncryptionKeysSection
        organizationId="org-one"
        isCurrentOrganization={() => true}
      />
    </QueryClientProvider>,
  );

  expect(await screen.findByRole("button", { name: "Retry" })).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "New data encryption key" }),
  ).toBeTruthy();
  client.clear();
});
