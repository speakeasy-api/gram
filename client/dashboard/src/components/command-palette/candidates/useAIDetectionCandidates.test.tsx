import {
  QueryClient,
  QueryClientProvider,
  keepPreviousData,
} from "@tanstack/react-query";
import { act, renderHook, waitFor, cleanup } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const mocks = vi.hoisted(() => ({
  orgId: "org-1",
  request: vi.fn(),
  navigate: vi.fn(),
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: mocks.orgId }),
  useProject: () => ({ id: "project-1" }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({
    access: {
      searchAIDetections: ({ q }: { q: string }) =>
        mocks.request(mocks.orgId, q),
    },
  }),
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("react-router", async (original) => ({
  ...(await original<typeof import("react-router")>()),
  useNavigate: () => mocks.navigate,
}));
import { useAIDetectionCandidates } from "./useAIDetectionCandidates";
import { prefilter, rank } from "../ranker";
function render(enabled = true, query = "Agent", retainPrevious = false) {
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        placeholderData: retainPrevious ? keepPreviousData : undefined,
      },
    },
  });
  const hook = renderHook(
    ({ enabled, query }) => useAIDetectionCandidates({ enabled, query }),
    {
      initialProps: { enabled, query },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>
          <MemoryRouter>{children}</MemoryRouter>
        </QueryClientProvider>
      ),
    },
  );
  return { ...hook, client };
}
afterEach(cleanup);
beforeEach(() => {
  mocks.orgId = "org-1";
  mocks.navigate.mockReset();
  mocks.request.mockReset().mockResolvedValue({
    detections: [
      {
        category: "assistant",
        targetId: "acme/agent_1",
        displayName: "Agent One",
      },
    ],
  });
});
describe("detected AI launcher resources", () => {
  it("retains API-confirmed punctuation substrings but drops previous-query placeholders", async () => {
    mocks.request
      .mockResolvedValueOnce({
        detections: [
          {
            category: "assistant",
            targetId: "cpp-assistant",
            displayName: "C++ Assistant",
          },
        ],
      })
      .mockImplementation(() => new Promise(() => {}));
    const hook = render(true, " ++ ", true);
    await waitFor(() => expect(hook.result.current).toHaveLength(1));
    const confirmed = hook.result.current[0]!;
    expect(confirmed.aiDetectionSearchQuery).toBe("++");
    expect(rank(prefilter("++", hook.result.current))).toHaveLength(1);
    void confirmed.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/org/projects/project/shadow-ai/assistants/cpp-assistant",
    );
    hook.rerender({ enabled: true, query: "--" });
    expect(hook.result.current).toEqual([]);
    await waitFor(() =>
      expect(mocks.request).toHaveBeenCalledWith("org-1", "--"),
    );
    expect(hook.result.current).toEqual([]);
    expect(rank(prefilter("--", [confirmed]))).toEqual([]);
  });

  it("indexes name and ID and opens the shared encoded evidence destination", async () => {
    const { result } = render();
    await waitFor(() => expect(result.current).toHaveLength(1));
    expect(result.current[0]!.title).toBe("Agent One");
    expect(result.current[0]!.keywords).toContain("acme/agent_1");
    void result.current[0]!.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/org/projects/project/shadow-ai/assistants/acme%2Fagent_1",
    );
  });
  it.each([".", ".."])(
    "keeps raw target %s in launcher results and opens its safe destination",
    async (targetId) => {
      mocks.request.mockResolvedValue({
        detections: [
          { category: "assistant", targetId, displayName: "Custom tool" },
        ],
      });
      const hook = render(true, targetId);
      await waitFor(() => expect(hook.result.current).toHaveLength(1));
      const rows = rank(prefilter(targetId, hook.result.current));
      expect(rows).toHaveLength(1);
      void rows[0]!.candidate.run("open");
      expect(mocks.navigate).toHaveBeenCalledWith(
        `/org/projects/project/shadow-ai/assistants/_?targetId=${targetId}`,
      );
    },
  );
  it.each(["cursor", "custom-editor"])(
    "opens the exact detection %s ahead of token-only matches",
    async (targetId) => {
      mocks.request.mockResolvedValue({
        detections: [
          {
            category: "assistant",
            targetId: "cursor-helper",
            displayName: "Bot",
          },
          { category: "assistant", targetId, displayName: "Cursor" },
        ],
      });
      const hook = render(true, "cursor");
      await waitFor(() => expect(hook.result.current).toHaveLength(2));
      const rows = rank(prefilter("cursor", hook.result.current));
      expect(rows[0]!.candidate.title).toBe("Cursor");
      void rows[0]!.candidate.run("open");
      expect(mocks.navigate).toHaveBeenCalledWith(
        `/org/projects/project/shadow-ai/assistants/${targetId}`,
      );
    },
  );
  it.each([
    ["ΟΣ", "οσ"],
    ["οσ", "ΟΣ"],
    ["İ", "i"],
  ])(
    "retains and opens backend exact name %s / %s",
    async (query, displayName) => {
      mocks.request.mockResolvedValue({
        detections: [
          { category: "assistant", targetId: "unicode-editor", displayName },
        ],
      });
      const hook = render(true, query);
      await waitFor(() => expect(hook.result.current).toHaveLength(1));
      const rows = rank(prefilter(query, hook.result.current));
      expect(rows).toHaveLength(1);
      void rows[0]!.candidate.run("open");
      expect(mocks.navigate).toHaveBeenCalledWith(
        "/org/projects/project/shadow-ai/assistants/unicode-editor",
      );
    },
  );

  it("does not fetch or expose cached names when disabled", async () => {
    const hook = render(false);
    expect(hook.result.current).toEqual([]);
    expect(mocks.request).not.toHaveBeenCalled();
    hook.rerender({ enabled: true, query: "Agent" });
    await waitFor(() => expect(hook.result.current).toHaveLength(1));
    hook.rerender({ enabled: false, query: "Agent" });
    expect(hook.result.current).toEqual([]);
  });
  it("hides cached detections after a same-query 403 and restores them on recovery", async () => {
    const hook = render();
    await waitFor(() => expect(hook.result.current).toHaveLength(1));
    const queryKey = [
      "command-palette",
      "ai-detections",
      "org-1",
      "project-1",
      "Agent",
    ];
    const cachedData = hook.client.getQueryData(queryKey);
    const forbidden = Object.assign(new Error("Forbidden"), {
      statusCode: 403,
    });
    mocks.request.mockRejectedValueOnce(forbidden);

    await act(async () => {
      await hook.client.refetchQueries({ queryKey, exact: true });
    });
    await waitFor(() => expect(hook.result.current).toEqual([]));
    expect(hook.client.getQueryState(queryKey)?.error).toBe(forbidden);
    // React Query retains successful data even when the same-key refetch fails.
    expect(hook.client.getQueryData(queryKey)).toBe(cachedData);

    await act(async () => {
      await hook.client.refetchQueries({ queryKey, exact: true });
    });
    await waitFor(() => expect(hook.result.current).toHaveLength(1));
    expect(hook.result.current[0]?.title).toBe("Agent One");
    expect(mocks.request).toHaveBeenCalledTimes(3);
    expect(hook.client.getQueryData(queryKey)).toBe(cachedData);
  });
  it("does not leak cached detections after changing organizations", async () => {
    const hook = render();
    await waitFor(() => expect(hook.result.current).toHaveLength(1));
    mocks.orgId = "org-2";
    mocks.request.mockResolvedValue({ detections: [] });
    hook.rerender({ enabled: true, query: "Agent" });
    expect(hook.result.current).toEqual([]);
    await waitFor(() =>
      expect(mocks.request).toHaveBeenCalledWith("org-2", "Agent"),
    );
  });
  it("searches by the trimmed query and never fetches on cold open", async () => {
    const hook = render(true, " ");
    expect(mocks.request).not.toHaveBeenCalled();
    hook.rerender({ enabled: true, query: "x".repeat(129) });
    expect(mocks.request).not.toHaveBeenCalled();
    hook.rerender({ enabled: true, query: "  late-target  " });
    await waitFor(() =>
      expect(mocks.request).toHaveBeenCalledWith("org-1", "late-target"),
    );
    hook.rerender({ enabled: true, query: "other-target" });
    expect(hook.result.current).toEqual([]);
    await waitFor(() =>
      expect(mocks.request).toHaveBeenCalledWith("org-1", "other-target"),
    );
  });
  it.each(["a", "é"])("fetches one-character exact query %s", async (query) => {
    render(true, ` ${query} `);
    await waitFor(() =>
      expect(mocks.request).toHaveBeenCalledWith("org-1", query),
    );
  });
  it("isolates inventory failures without repeated retries", async () => {
    mocks.request.mockRejectedValue(new Error("unavailable"));
    const hook = render();
    await waitFor(() => expect(mocks.request).toHaveBeenCalledTimes(1));
    expect(hook.result.current).toEqual([]);
  });
});
