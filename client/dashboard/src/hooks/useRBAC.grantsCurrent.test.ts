import { ListUserGrantsResult$inboundSchema } from "@gram/client/models/components/listusergrantsresult.js";
import { act, cleanup, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useRBAC } from "./useRBAC";

const mocks = vi.hoisted(() => ({ useGrants: vi.fn() }));
vi.mock("@gram/client/react-query/grants.js", () => ({
  useGrants: mocks.useGrants,
}));
vi.mock("@/contexts/Auth", () => ({
  useIsPlatformAdmin: () => true,
  useSession: () => ({ session: "test-session" }),
}));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  vi.useRealTimers();
});

const admin = ListUserGrantsResult$inboundSchema.parse({
  grants: [
    {
      scope: "org:admin",
      selectors: [{ resource_kind: "org", resource_id: "*" }],
    },
  ],
});

// A role preview change refetches grants but keeps the old ones until the answer: they are
// not current until a response newer than the change arrives.
describe("grantsCurrent", () => {
  it("is false from a role preview change until newer grants arrive", () => {
    vi.useFakeTimers({ toFake: ["Date"], now: 1_000 });
    mocks.useGrants.mockReturnValue({
      data: admin,
      dataUpdatedAt: 1_000,
      isLoading: false,
      error: null,
    });
    const { result, rerender } = renderHook(() => useRBAC());
    expect(result.current.grantsCurrent).toBe(true);

    vi.setSystemTime(2_000);
    act(() => {
      window.dispatchEvent(new Event("rbac-override-change"));
    });
    // The new response is still pending: the admin grants are the old role's.
    expect(result.current.grantsCurrent).toBe(false);
    expect(result.current.hasScope("org:admin")).toBe(true);

    mocks.useGrants.mockReturnValue({
      data: ListUserGrantsResult$inboundSchema.parse({ grants: [] }),
      dataUpdatedAt: 3_000,
      isLoading: false,
      error: null,
    });
    rerender();
    expect(result.current.grantsCurrent).toBe(true);
    expect(result.current.hasScope("org:admin")).toBe(false);
  });

  it("is false before any grants load", () => {
    mocks.useGrants.mockReturnValue({
      data: undefined,
      dataUpdatedAt: 0,
      isLoading: true,
      error: null,
    });
    expect(renderHook(() => useRBAC()).result.current.grantsCurrent).toBe(
      false,
    );
  });
});
