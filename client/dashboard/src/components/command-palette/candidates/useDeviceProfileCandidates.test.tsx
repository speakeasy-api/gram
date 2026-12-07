import { waitForHookState as waitFor } from "@/test/waitForHookState";
import { renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  requests: 0,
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
    deviceProfiles: {
      detail: { href: (id: string) => `/device-profiles/${id}` },
    },
  }),
}));
vi.mock("react-router", () => ({ useNavigate: () => state.navigate }));
vi.mock("@gram/client/react-query/deviceProfiles.js", () => ({
  buildDeviceProfilesQuery: () => ({
    queryKey: ["deviceProfiles"],
    queryFn: async () => {
      state.requests += 1;
      return {
        profiles: [
          { id: "dp-1", name: "Contractors" },
          { id: "dp-2", name: "Dev - Bedrock us-east-1" },
        ],
      };
    },
  }),
}));

import { useDeviceProfileCandidates } from "./useDeviceProfileCandidates";

function setup(enabled: boolean) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(
    ({ open }) => useDeviceProfileCandidates({ enabled: open }),
    { initialProps: { open: enabled }, wrapper },
  );
  return { ...hook, client };
}

it("offers each profile by name and opens its editor", async () => {
  state.requests = 0;
  const { result, unmount, client } = setup(true);
  try {
    await waitFor(() => expect(result.current).toHaveLength(2));
    expect(result.current.map((c) => c.title)).toEqual([
      "Contractors",
      "Dev - Bedrock us-east-1",
    ]);
    await result.current[0]!.run("open");
    expect(state.navigate).toHaveBeenCalledWith("/device-profiles/dp-1");
  } finally {
    unmount();
    client.clear();
  }
});

it("fetches nothing while the palette is closed", async () => {
  state.requests = 0;
  const { result, unmount, client } = setup(false);
  try {
    await Promise.resolve();
    expect(result.current).toEqual([]);
    expect(state.requests).toBe(0);
  } finally {
    unmount();
    client.clear();
  }
});
