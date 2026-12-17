import { waitForHookState as waitFor } from "@/test/waitForHookState";
import { renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { beforeEach, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  keyRequests: 0,
  entitled: true,
  navigate: vi.fn(),
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-one" }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({}),
}));
vi.mock("@/routes", () => ({
  useOrgRoutes: () => ({
    dataEncryption: {
      keyDetail: {
        href: (provider: string, id: string) =>
          `/data-encryption/${provider}/${id}`,
      },
    },
  }),
}));
vi.mock("react-router", () => ({ useNavigate: () => state.navigate }));
vi.mock("@gram/client/react-query/productFeatures.js", () => ({
  useProductFeatures: (
    _request: unknown,
    _security: unknown,
    options: { enabled?: boolean },
  ) => ({
    data:
      options.enabled === false
        ? undefined
        : { customerManagedEncryptionKeysEnabled: state.entitled },
  }),
}));
vi.mock("@gram/client/react-query/orgEncryptionKeys.js", () => ({
  buildOrgEncryptionKeysQuery: () => ({
    queryKey: ["orgEncryptionKeys"],
    queryFn: async () => {
      state.keyRequests += 1;
      return {
        keys: [
          {
            id: "key-1",
            name: "Speakeasy-managed organization encryption key",
            provider: "gcp_kms",
            managed: true,
          },
          {
            id: "key-2",
            name: "Production data key",
            provider: "gcp_kms",
            managed: false,
          },
        ],
      };
    },
  }),
}));

import { useDataEncryptionKeyCandidates } from "./useDataEncryptionKeyCandidates";

beforeEach(() => {
  state.keyRequests = 0;
  state.entitled = true;
  state.navigate.mockReset();
});

function setup(enabled: boolean) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(
    ({ open }) => useDataEncryptionKeyCandidates({ enabled: open }),
    { initialProps: { open: enabled }, wrapper },
  );
  return { ...hook, client };
}

it("offers each data encryption key by name and opens its detail page", async () => {
  const { result, unmount, client } = setup(true);
  try {
    await waitFor(() => expect(result.current).toHaveLength(2));
    expect(result.current.map((c) => [c.title, c.detail])).toEqual([
      [
        "Speakeasy-managed organization encryption key",
        "Data encryption key · Speakeasy-managed",
      ],
      ["Production data key", "Data encryption key · Google Cloud KMS"],
    ]);
    expect(result.current[1]!.keywords).toContain("customer-managed key");
    await result.current[1]!.run("open");
    expect(state.navigate).toHaveBeenCalledWith("/data-encryption/gcp/key-2");
  } finally {
    unmount();
    client.clear();
  }
});

it("fetches nothing while the palette is closed", async () => {
  const { result, unmount, client } = setup(false);
  try {
    await Promise.resolve();
    expect(result.current).toEqual([]);
    expect(state.keyRequests).toBe(0);
  } finally {
    unmount();
    client.clear();
  }
});

it("lists nothing for an organization without customer-managed keys", async () => {
  state.entitled = false;
  const { result, unmount, client } = setup(true);
  try {
    await Promise.resolve();
    expect(result.current).toEqual([]);
    expect(state.keyRequests).toBe(0);
  } finally {
    unmount();
    client.clear();
  }
});

it("caches the list per organization", async () => {
  const { result, unmount, client } = setup(true);
  try {
    await waitFor(() => expect(result.current).toHaveLength(2));
    const keys = client
      .getQueryCache()
      .getAll()
      .map((query) => query.queryKey);
    expect(keys).toContainEqual([
      "orgEncryptionKeys",
      { organizationId: "org-one" },
    ]);
  } finally {
    unmount();
    client.clear();
  }
});
