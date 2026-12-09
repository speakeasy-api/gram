import { renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { usePendingApprovalCount } from "./pending-count";

const mocks = vi.hoisted(() => ({
  result: {} as Record<string, unknown>,
  options: [] as unknown[],
  requests: [] as unknown[],
}));

vi.mock("@/contexts/Sdk", () => ({
  useProjectSlugForRequests: () => "payments",
}));

vi.mock("@gram/client/react-query/riskListApprovals.js", () => ({
  useRiskListApprovals: (request: unknown, _: unknown, options: unknown) => {
    mocks.requests.push(request);
    mocks.options.push(options);
    return mocks.result;
  },
}));

beforeEach(() => {
  mocks.options.length = 0;
  mocks.requests.length = 0;
});

describe("usePendingApprovalCount", () => {
  it("counts pending calls in the active project, and 100+ past one page", () => {
    mocks.result = { data: { approvals: [{}, {}] } };
    expect(renderHook(() => usePendingApprovalCount(true)).result.current).toBe(
      2,
    );
    expect(mocks.requests[0]).toEqual({
      status: "pending",
      limit: 100,
      gramProject: "payments",
    });

    mocks.result = { data: { approvals: [], nextCursor: "next" } };
    expect(renderHook(() => usePendingApprovalCount(true)).result.current).toBe(
      "100+",
    );
  });

  it("hides the count when the list fails, without throwing to the page", () => {
    mocks.result = { isError: true, data: undefined };
    expect(
      renderHook(() => usePendingApprovalCount(true)).result.current,
    ).toBeUndefined();
    expect(mocks.options[0]).toMatchObject({ throwOnError: false });
  });
});
