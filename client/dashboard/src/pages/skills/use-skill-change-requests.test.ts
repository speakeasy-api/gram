import { cleanup, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  isChangeRequestStatus,
  useSkillChangeRequest,
  useSkillChangeRequestList,
  useSkillVersionsById,
} from "./use-skill-change-requests";

/** What one paged query reports, as far as these hooks read it. */
type PagedQuery = {
  ids: string[][] | undefined;
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  isFetchNextPageError: boolean;
  error: Error | null;
};

const testState = vi.hoisted(() => ({
  changeRequests: {} as Record<string, Partial<PagedQuery>>,
  versions: {} as Partial<PagedQuery>,
  enabled: {} as Record<string, boolean | undefined>,
  fetchNextPage: {} as Record<string, ReturnType<typeof vi.fn>>,
}));

function paged(
  name: string,
  key: "changeRequests" | "versions",
  state: Partial<PagedQuery>,
) {
  const fetchNextPage = (testState.fetchNextPage[name] ??= vi.fn(() =>
    Promise.resolve(),
  ));
  const pages = state.ids?.map((ids) => ({
    result: { [key]: ids.map((id) => ({ id })) },
  }));
  return {
    data: pages ? { pages } : undefined,
    isPending: !pages && !state.error,
    isFetching: false,
    hasNextPage: state.hasNextPage ?? false,
    isFetchingNextPage: state.isFetchingNextPage ?? false,
    isFetchNextPageError: state.isFetchNextPageError ?? false,
    error: state.error ?? null,
    fetchNextPage,
    refetch: vi.fn(),
  };
}

vi.mock("@gram/client/react-query/skillChangeRequests.js", () => ({
  useSkillChangeRequestsInfinite: (
    request: { status: string },
    _security: unknown,
    options: { enabled?: boolean },
  ) => {
    testState.enabled[request.status] = options.enabled;
    // A query that is switched off reports nothing, whatever it could load.
    return paged(
      request.status,
      "changeRequests",
      options.enabled === false
        ? {}
        : (testState.changeRequests[request.status] ?? {}),
    );
  },
}));
vi.mock("@gram/client/react-query/skillVersions.js", () => ({
  useSkillVersionsInfinite: (
    _request: unknown,
    _security: unknown,
    options: { enabled?: boolean },
  ) => {
    testState.enabled.versions = options.enabled;
    return paged(
      "versions",
      "versions",
      options.enabled === false ? {} : testState.versions,
    );
  },
}));

afterEach(() => {
  cleanup();
  testState.changeRequests = {};
  testState.versions = {};
  testState.enabled = {};
  testState.fetchNextPage = {};
});

describe("isChangeRequestStatus", () => {
  it("knows the three statuses and nothing else", () => {
    expect(["open", "merged", "closed"].every(isChangeRequestStatus)).toBe(
      true,
    );
    expect(isChangeRequestStatus("out_of_date")).toBe(false);
    expect(isChangeRequestStatus(null)).toBe(false);
  });
});

describe("useSkillChangeRequestList", () => {
  it("joins the pages and keeps fetching until it has them all", () => {
    testState.changeRequests.open = {
      ids: [["a", "b"], ["c"]],
      hasNextPage: true,
    };
    const { result } = renderHook(() =>
      useSkillChangeRequestList("skill_a", "open"),
    );
    expect(result.current.changeRequests.map((cr) => cr.id)).toEqual([
      "a",
      "b",
      "c",
    ]);
    expect(result.current.loaded).toBe(true);
    expect(result.current.complete).toBe(false);
    expect(testState.fetchNextPage.open).toHaveBeenCalledTimes(1);
  });

  it("is complete once no page is left", () => {
    testState.changeRequests.merged = { ids: [["a"]] };
    const { result } = renderHook(() =>
      useSkillChangeRequestList("skill_a", "merged"),
    );
    expect(result.current.complete).toBe(true);
    expect(result.current.incomplete).toBe(false);
    expect(testState.fetchNextPage.merged).not.toHaveBeenCalled();
  });

  it("stops and reports a cut-short list when a later page fails", () => {
    testState.changeRequests.open = {
      ids: [["a"]],
      hasNextPage: true,
      isFetchNextPageError: true,
      error: new Error("page two failed"),
    };
    const { result } = renderHook(() =>
      useSkillChangeRequestList("skill_a", "open"),
    );
    expect(result.current.incomplete).toBe(true);
    // What did load is still shown, so this is not the list's error.
    expect(result.current.error).toBeNull();
    expect(testState.fetchNextPage.open).not.toHaveBeenCalled();

    result.current.loadMore();
    expect(testState.fetchNextPage.open).toHaveBeenCalledTimes(1);
  });

  it("reports the error when nothing could be loaded", () => {
    testState.changeRequests.open = { error: new Error("no connection") };
    const { result } = renderHook(() =>
      useSkillChangeRequestList("skill_a", "open"),
    );
    expect(result.current.error?.message).toBe("no connection");
    expect(result.current.changeRequests).toEqual([]);
  });
});

describe("useSkillChangeRequest", () => {
  it("finds an open change request without reading the other lists", () => {
    testState.changeRequests.open = { ids: [["a", "b"]], hasNextPage: true };
    const { result } = renderHook(() => useSkillChangeRequest("skill_a", "b"));
    expect(result.current.changeRequest?.id).toBe("b");
    expect(result.current.loaded).toBe(true);
    expect(testState.enabled.merged).toBe(false);
    expect(testState.enabled.closed).toBe(false);
    // It is found, so the rest of the open ones are not fetched for it.
    expect(testState.fetchNextPage.open).not.toHaveBeenCalled();
  });

  it("keeps reading the open ones before it looks anywhere else", () => {
    testState.changeRequests.open = { ids: [["a"]], hasNextPage: true };
    const { result } = renderHook(() => useSkillChangeRequest("skill_a", "z"));
    expect(result.current.loaded).toBe(false);
    expect(testState.fetchNextPage.open).toHaveBeenCalledTimes(1);
    expect(testState.enabled.merged).toBe(false);
  });

  it("finds a merged or closed one once it is not among the open ones", () => {
    testState.changeRequests.open = { ids: [["a"]] };
    testState.changeRequests.merged = { ids: [["m"]] };
    testState.changeRequests.closed = { ids: [["c"]] };
    const merged = renderHook(() => useSkillChangeRequest("skill_a", "m"));
    expect(testState.enabled.merged).toBe(true);
    expect(testState.enabled.closed).toBe(true);
    expect(merged.result.current.changeRequest?.id).toBe("m");
    expect(merged.result.current.loaded).toBe(true);

    const closed = renderHook(() => useSkillChangeRequest("skill_a", "c"));
    expect(closed.result.current.changeRequest?.id).toBe("c");
  });

  it("gives up, loaded, when no list holds it", () => {
    testState.changeRequests.open = { ids: [["a"]] };
    testState.changeRequests.merged = { ids: [[]] };
    testState.changeRequests.closed = { ids: [[]] };
    const { result } = renderHook(() => useSkillChangeRequest("skill_a", "z"));
    expect(result.current.changeRequest).toBeUndefined();
    expect(result.current.loaded).toBe(true);
    expect(result.current.error).toBeNull();
  });

  it("is still loading while a later list is being read", () => {
    testState.changeRequests.open = { ids: [["a"]] };
    testState.changeRequests.merged = { ids: [[]] };
    const { result } = renderHook(() => useSkillChangeRequest("skill_a", "z"));
    expect(result.current.loaded).toBe(false);
  });

  it("reads nothing when there is no id to look for", () => {
    testState.changeRequests.open = { ids: [["a"]] };
    const { result } = renderHook(() =>
      useSkillChangeRequest("skill_a", undefined),
    );
    expect(testState.enabled.open).toBe(false);
    expect(result.current.changeRequest).toBeUndefined();
    expect(result.current.loaded).toBe(true);
  });

  it("reports the error when the open ones cannot be loaded", () => {
    testState.changeRequests.open = { error: new Error("no connection") };
    const { result } = renderHook(() => useSkillChangeRequest("skill_a", "a"));
    expect(result.current.error?.message).toBe("no connection");
    expect(result.current.loaded).toBe(true);
  });
});

describe("useSkillVersionsById", () => {
  it("reads nothing when no version is wanted", () => {
    const { result } = renderHook(() =>
      useSkillVersionsById("skill_a", [undefined]),
    );
    expect(testState.enabled.versions).toBe(false);
    expect(result.current.loaded).toBe(true);
    expect(result.current.versions.size).toBe(0);
  });

  it("reads back through the versions until it has each one", () => {
    testState.versions = { ids: [["v3", "v2"]], hasNextPage: true };
    const missing = renderHook(() =>
      useSkillVersionsById("skill_a", ["v3", "v1"]),
    );
    expect(missing.result.current.loaded).toBe(false);
    expect(testState.fetchNextPage.versions).toHaveBeenCalledTimes(1);

    testState.fetchNextPage.versions?.mockClear();
    const found = renderHook(() =>
      useSkillVersionsById("skill_a", ["v3", "v2", undefined]),
    );
    expect(found.result.current.loaded).toBe(true);
    expect(found.result.current.versions.get("v2")?.id).toBe("v2");
    // Both are in hand, so older pages are left alone.
    expect(testState.fetchNextPage.versions).not.toHaveBeenCalled();
  });

  it("is loaded, without the version, once there is nothing left to read", () => {
    testState.versions = { ids: [["v3"]] };
    const { result } = renderHook(() =>
      useSkillVersionsById("skill_a", ["v1"]),
    );
    expect(result.current.loaded).toBe(true);
    expect(result.current.versions.has("v1")).toBe(false);
  });
});
