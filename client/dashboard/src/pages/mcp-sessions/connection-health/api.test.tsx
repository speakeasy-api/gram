import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  CONNECTION_HEALTH_QUERY_ROOT,
  resetSuspectedProblems,
  useAttemptHere,
  useProjectSuspectedProblems,
  useSuspectedProblems,
} from "./api";

const mocks = vi.hoisted(() => ({
  scopeOverride: null as string | null,
  listProjectSuspectedProblems: vi.fn(),
  getAttemptCounts: vi.fn(),
  markServed: vi.fn(),
}));

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-1", slug: "project" }),
  useSession: () => ({
    session: "s",
    user: { id: "user-1" },
    organization: { id: "org-1" },
  }),
}));
vi.mock("./flag", () => ({
  markConnectionHealthServed: (...args: unknown[]) => mocks.markServed(...args),
}));
vi.mock("@gram/client/react-query/_context.js", () => ({
  useGramContext: () => ({}),
}));
vi.mock("@/hooks/useRBACScopeOverride", () => ({
  useRBACScopeOverride: () => mocks.scopeOverride,
}));
vi.mock("./sdk", () => ({
  listProjectSuspectedProblems: (...args: unknown[]) =>
    mocks.listProjectSuspectedProblems(...args),
  listSuspectedProblems: () => new Promise(() => undefined),
  getAttempt: () =>
    Promise.resolve({
      loggingEnabled: true,
      viewerScope: "all",
      found: true,
      attempt: { id: "attempt-1", server: { id: "srv_1" } },
    }),
  getAttemptCounts: (...args: unknown[]) => mocks.getAttemptCounts(...args),
}));

describe("problem reads", () => {
  beforeEach(() => {
    mocks.scopeOverride = null;
    mocks.listProjectSuspectedProblems.mockReset();
    mocks.listProjectSuspectedProblems.mockReturnValue(
      new Promise(() => undefined),
    );
  });

  it("does not reuse project problems across role previews", async () => {
    const client = new QueryClient();
    const cached = { problems: [], loggingEnabled: true };
    const fresh = { problems: [], loggingEnabled: false };
    mocks.listProjectSuspectedProblems.mockResolvedValue(cached);
    const { result, rerender } = renderHook(
      () => useProjectSuspectedProblems({ limit: 6, enabled: true }),
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      },
    );
    await waitFor(() => expect(result.current.data).toBe(cached));

    mocks.listProjectSuspectedProblems.mockResolvedValue(fresh);
    mocks.scopeOverride = "project:read";
    rerender();
    await waitFor(() => expect(result.current.data).toBe(fresh));
    expect(mocks.listProjectSuspectedProblems).toHaveBeenCalledTimes(2);

    await act(() => resetSuspectedProblems(client));
    expect(mocks.listProjectSuspectedProblems).toHaveBeenCalledTimes(3);
    expect(
      client
        .getQueryCache()
        .findAll({ queryKey: [CONNECTION_HEALTH_QUERY_ROOT] })
        .filter((q) => q.state.data === cached),
    ).toEqual([]);
  });

  it("refetches on window focus only for the project-wide read", () => {
    const client = new QueryClient();
    renderHook(
      () => {
        useProjectSuspectedProblems({ limit: 6, enabled: true });
        useSuspectedProblems({ providerId: "iss-1" });
      },
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      },
    );
    const focus = (name: string) =>
      client
        .getQueryCache()
        .findAll()
        .find((q) => q.queryKey.includes(name))?.observers[0]?.options
        .refetchOnWindowFocus;
    expect(focus("listProjectSuspectedProblems")).toBe(true);
    expect(focus("listSuspectedProblems")).toBe(false);
  });
});

describe("attempt lookups", () => {
  it("asks whether an attempt belongs to the provider with its server as the read's own server", async () => {
    mocks.getAttemptCounts.mockResolvedValue({
      loggingEnabled: true,
      viewerScope: "all",
      totalAttempts: 1,
    });
    const client = new QueryClient();
    const { result } = renderHook(
      () => useAttemptHere("attempt-1", "provider-1"),
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      },
    );
    await waitFor(() => expect(result.current.attempt?.id).toBe("attempt-1"));
    const request = mocks.getAttemptCounts.mock.calls[0]?.[2] as {
      serverId?: string;
      filters?: { serverIds?: string[] };
    };
    expect(request.serverId).toBe("srv_1");
    expect(request.filters?.serverIds).toBeUndefined();
  });
});

describe("health flag latch", () => {
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={new QueryClient()}>
      {children}
    </QueryClientProvider>
  );
  beforeEach(() => mocks.markServed.mockReset());

  it("marks the organization served when a read succeeds", async () => {
    mocks.listProjectSuspectedProblems.mockResolvedValue({ problems: [] });
    const { result } = renderHook(
      () => useProjectSuspectedProblems({ limit: 6, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(mocks.markServed).toHaveBeenCalledWith("user-1", "org-1");
  });

  it("does not mark it when a read is refused", async () => {
    mocks.listProjectSuspectedProblems.mockRejectedValue(
      new GramError("not found", {
        response: new Response(null, { status: 404 }),
        request: new Request("https://example.com/rpc/health"),
        body: "",
      }),
    );
    const { result } = renderHook(
      () => useProjectSuspectedProblems({ limit: 6, enabled: true }),
      { wrapper },
    );
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(mocks.markServed).not.toHaveBeenCalled();
  });
});
