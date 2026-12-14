// @vitest-environment node
import type { GramCore } from "@gram/client/core.js";
import { describe, expect, it, vi } from "vitest";
import { QueryClient, QueryObserver } from "@tanstack/react-query";
import {
  buildOrganizationSetupTasksQuery,
  invalidateOrganizationSetupTasks,
} from "./useOrganizationSetupTasks";

describe("buildOrganizationSetupTasksQuery", () => {
  it("isolates exact optional lookup without enabling the hidden-task list", () => {
    const client = {} as GramCore;
    const visible = buildOrganizationSetupTasksQuery(
      client,
      "org-first",
      false,
    );
    const capture = buildOrganizationSetupTasksQuery(
      client,
      "org-first",
      false,
      {},
      "claude-org-instructions",
    );
    const other = buildOrganizationSetupTasksQuery(
      client,
      "org-first",
      false,
      {},
      "identity-provider",
    );
    expect(capture.queryKey).not.toEqual(visible.queryKey);
    expect(capture.queryKey).not.toEqual(other.queryKey);
    expect(capture.queryKey).toContainEqual({
      includeHidden: false,
      gramSession: "",
      taskKey: "claude-org-instructions",
    });
  });

  it("isolates setup task state by organization and hidden mode", () => {
    const client = {} as GramCore;
    const first = buildOrganizationSetupTasksQuery(client, "org-first", false);
    const second = buildOrganizationSetupTasksQuery(
      client,
      "org-second",
      false,
    );
    const hidden = buildOrganizationSetupTasksQuery(client, "org-first", true);

    expect(first.queryKey).not.toEqual(second.queryKey);
    expect(first.queryKey).not.toEqual(hidden.queryKey);
    expect(first.throwOnError).toBe(false);
    expect(
      buildOrganizationSetupTasksQuery(client, "org-first", false, {
        throwOnError: true,
      }).throwOnError,
    ).toBe(true);
    expect(first.queryKey).toEqual([
      "@gram/client",
      "organizations",
      "listSetupTasks",
      { includeHidden: false, gramSession: "" },
      { organizationId: "org-first" },
    ]);
  });
});

it("refreshes both active setup queries for this organization without refreshing another organization", async () => {
  const queryClient = new QueryClient();
  const client = {} as GramCore;
  const queries = [
    buildOrganizationSetupTasksQuery(client, "org-first", false),
    buildOrganizationSetupTasksQuery(
      client,
      "org-first",
      false,
      {},
      "claude-org-instructions",
    ),
    buildOrganizationSetupTasksQuery(client, "org-second", false),
  ];
  const refreshes = queries.map(() =>
    vi.fn().mockResolvedValue({ completedByFact: true }),
  );
  const observers = queries.map(
    (query, index) =>
      new QueryObserver(queryClient, {
        queryKey: query.queryKey,
        queryFn: refreshes[index],
        initialData: { completedByFact: false },
        staleTime: Infinity,
      }),
  );
  const unsubscribes = observers.map((observer) =>
    observer.subscribe(() => {}),
  );
  try {
    await invalidateOrganizationSetupTasks(queryClient, "org-first");
    expect(refreshes[0]).toHaveBeenCalledOnce();
    expect(refreshes[1]).toHaveBeenCalledOnce();
    expect(refreshes[2]).not.toHaveBeenCalled();
    expect(observers[1]!.getCurrentResult().data).toEqual({
      completedByFact: true,
    });
    expect(observers[2]!.getCurrentResult().data).toEqual({
      completedByFact: false,
    });
  } finally {
    for (const unsubscribe of unsubscribes) unsubscribe();
    queryClient.clear();
  }
});

it("propagates refresh errors only when explicitly requested", async () => {
  const queryClient = new QueryClient();
  const query = buildOrganizationSetupTasksQuery(
    {} as GramCore,
    "org-first",
    false,
  );
  const error = new Error("refresh unavailable");
  const queryFn = vi.fn().mockRejectedValue(error);
  const observer = new QueryObserver(queryClient, {
    queryKey: query.queryKey,
    queryFn,
    initialData: { completedByFact: false },
    staleTime: Infinity,
    retry: false,
  });
  const unsubscribe = observer.subscribe(() => {});
  try {
    await expect(
      invalidateOrganizationSetupTasks(queryClient, "org-first"),
    ).resolves.toBeUndefined();
    await expect(
      invalidateOrganizationSetupTasks(queryClient, "org-first", {
        throwOnError: true,
      }),
    ).rejects.toBe(error);
    expect(queryFn).toHaveBeenCalledTimes(2);
    expect(observer.getCurrentResult().data).toEqual({
      completedByFact: false,
    });
  } finally {
    unsubscribe();
    queryClient.clear();
  }
});
