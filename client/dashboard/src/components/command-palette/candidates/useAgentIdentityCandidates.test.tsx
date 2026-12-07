import { act, renderHook } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  organization: { id: "org-one", slug: "acme" },
  session: {
    user: { id: "user-one" },
    organizationOverride: false,
    impersonatorEmail: undefined as string | undefined,
  },
  sdk: { name: "sdk" },
  projectSlug: "project-one",
  projectId: "project-one-id",
  routeProjectSlug: "project-one" as string | undefined,
  scopeOverride: null as string | null,
  search: "?range=30d&from=2025-01-01&to=2025-01-31&tab=ignored",
  navigate: vi.fn(),
  queryOptions: undefined as Record<string, unknown> | undefined,
  queryData: undefined as
    | {
        pages: Array<{
          items: Array<{
            id: string;
            name: string;
            permissions?: { write: boolean };
          }>;
        }>;
      }
    | undefined,
  hasNextPage: false,
  isFetchingNextPage: false,
  isFetchNextPageError: false,
  fetchNextPage: vi.fn<() => Promise<unknown>>(),
  fetchRegisteredAgents: vi.fn(),
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => mocks.organization,
  useProject: () => ({ id: mocks.projectId, slug: mocks.projectSlug }),
  useSession: () => mocks.session,
}));
vi.mock("@/hooks/useRBACScopeOverride", () => ({
  useRBACScopeOverride: () => mocks.scopeOverride,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => mocks.sdk,
  useProjectSlugForRequests: () => mocks.projectSlug,
  useSlugs: () => ({ orgSlug: "acme", projectSlug: mocks.routeProjectSlug }),
}));
vi.mock("react-router", async (importOriginal) => ({
  ...(await importOriginal<typeof import("react-router")>()),
  useLocation: () => ({ pathname: "/", search: mocks.search }),
  useNavigate: () => mocks.navigate,
}));
vi.mock("@tanstack/react-query", () => ({
  useInfiniteQuery: (options: Record<string, unknown>) => {
    mocks.queryOptions = options;
    return {
      data: mocks.queryData,
      hasNextPage: mocks.hasNextPage,
      isFetchingNextPage: mocks.isFetchingNextPage,
      isFetchNextPageError: mocks.isFetchNextPageError,
      fetchNextPage: mocks.fetchNextPage,
    };
  },
}));
vi.mock("@/pages/identities/identityRoster", () => ({
  fetchRegisteredAgents: mocks.fetchRegisteredAgents,
}));

import { useAgentIdentityCandidates } from "./useAgentIdentityCandidates";

function queryEnabled(): boolean {
  return mocks.queryOptions?.enabled as boolean;
}

describe("useAgentIdentityCandidates", () => {
  beforeEach(() => {
    mocks.organization.id = "org-one";
    mocks.organization.slug = "acme";
    mocks.session.user.id = "user-one";
    mocks.session.organizationOverride = false;
    mocks.session.impersonatorEmail = undefined;
    mocks.projectId = "project-one-id";
    mocks.projectSlug = "project-one";
    mocks.routeProjectSlug = "project-one";
    mocks.scopeOverride = null;
    mocks.queryData = undefined;
    mocks.hasNextPage = false;
    mocks.isFetchingNextPage = false;
    mocks.isFetchNextPageError = false;
    mocks.fetchNextPage.mockReset().mockResolvedValue(undefined);
    mocks.queryOptions = undefined;
    mocks.navigate.mockReset();
    mocks.fetchRegisteredAgents.mockReset();
  });

  it("shares the identity roster cache and stays disabled while closed", async () => {
    const { result } = renderHook(() =>
      useAgentIdentityCandidates({ enabled: false }),
    );

    expect(result.current).toEqual([]);
    expect(mocks.queryOptions).toMatchObject({
      queryKey: [
        "identities",
        "registered-agents",
        "org-one",
        "user-one",
        "",
        "asc",
        "[]",
        "[]",
        "",
        null,
        "project-one-id",
      ],
      enabled: false,
      staleTime: 30_000,
      retry: false,
      throwOnError: false,
    });

    const signal = new AbortController().signal;
    await (
      mocks.queryOptions!.queryFn as (context: {
        signal: AbortSignal;
        pageParam: string | undefined;
      }) => Promise<unknown>
    )({ signal, pageParam: "next-cursor" });
    expect(mocks.fetchRegisteredAgents).toHaveBeenCalledWith(
      mocks.sdk,
      {
        projectId: "project-one-id",
        cursor: "next-cursor",
        limit: 50,
        search: "",
        sortOrder: "asc",
      },
      signal,
    );
    const getNextPage = mocks.queryOptions!.getNextPageParam as (page: {
      nextCursor?: string;
    }) => string | undefined;
    expect(getNextPage({ nextCursor: "next" })).toBe("next");
    expect(getNextPage({})).toBeUndefined();
    expect(mocks.fetchNextPage).not.toHaveBeenCalled();
  });

  it("separates project caches and keeps the org shell unscoped", async () => {
    const { rerender } = renderHook(() =>
      useAgentIdentityCandidates({ enabled: true }),
    );
    const key = () => mocks.queryOptions!.queryKey as unknown[];
    expect(key().at(-1)).toBe("project-one-id");

    mocks.routeProjectSlug = "project-two";
    rerender();
    expect(queryEnabled()).toBe(false);

    mocks.projectSlug = "project-two";
    mocks.projectId = "project-two-id";
    rerender();
    expect(queryEnabled()).toBe(true);
    expect(key().at(-1)).toBe("project-two-id");

    mocks.routeProjectSlug = undefined;
    rerender();
    expect(queryEnabled()).toBe(true);
    expect(key().at(-1)).toBeUndefined();
    await (
      mocks.queryOptions!.queryFn as (context: object) => Promise<unknown>
    )({});
    expect(mocks.fetchRegisteredAgents).toHaveBeenLastCalledWith(
      mocks.sdk,
      expect.objectContaining({ projectId: undefined }),
      undefined,
    );
  });

  it("queries agents in the read-only demo organization", () => {
    mocks.organization.slug = "acme-demo";

    renderHook(() => useAgentIdentityCandidates({ enabled: true }));

    expect(queryEnabled()).toBe(true);
  });

  it.each([
    ["support session", () => (mocks.session.organizationOverride = true)],
    [
      "impersonated session",
      () => (mocks.session.impersonatorEmail = "operator@example.test"),
    ],
  ])("does not expose agents in a %s", (_label, restrict) => {
    mocks.queryData = {
      pages: [{ items: [{ id: "agent-one", name: "Build bot" }] }],
    };
    restrict();

    const { result } = renderHook(() =>
      useAgentIdentityCandidates({ enabled: true }),
    );

    expect(queryEnabled()).toBe(false);
    expect(result.current).toEqual([]);
  });

  it("keeps registered agents discoverable under a narrowed override", () => {
    mocks.scopeOverride = "rbac-override:none";
    mocks.queryData = {
      pages: [
        {
          items: [
            {
              id: "agent-one",
              name: "Build bot",
              permissions: { write: false },
            },
          ],
        },
      ],
    };
    const { result } = renderHook(() =>
      useAgentIdentityCandidates({ enabled: true }),
    );
    expect(queryEnabled()).toBe(true);
    expect(result.current.map((candidate) => candidate.id)).toEqual([
      "agent-identity:agent-one",
      "agent-sign-in:agent-one",
    ]);
    expect(mocks.queryOptions?.queryKey).toContain("rbac-override:none");
  });

  it("maps names and canonical URNs without exposing them to intent ranking", () => {
    // On org routes, links use the request project as a fallback.
    mocks.routeProjectSlug = undefined;
    mocks.projectSlug = "request-project";
    mocks.queryData = {
      pages: [{ items: [{ id: "agent/one", name: "Release Agent" }] }],
    };

    const { result } = renderHook(() =>
      useAgentIdentityCandidates({ enabled: true }),
    );

    expect(queryEnabled()).toBe(true);
    expect(result.current[0]).toMatchObject({
      id: "agent-identity:agent/one",
      kind: "person",
      title: "Release Agent",
      detail: "Agent identity",
      keywords: ["agent", "agent/one", "agent:agent/one"],
      icon: "bot",
      group: "Identities",
      verbs: ["open"],
    });

    void result.current[0]!.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/request-project/identities/agent%3Aagent%2Fone/overview?range=30d&from=2025-01-01&to=2025-01-31",
    );
  });
  it("includes later pages and retries failed pagination on the next open", async () => {
    mocks.queryData = {
      pages: [
        { items: [{ id: "first", name: "Build Agent" }] },
        { items: [{ id: "last", name: "Release Agent" }] },
      ],
    };
    mocks.hasNextPage = true;
    mocks.isFetchingNextPage = false;
    mocks.isFetchNextPageError = false;
    mocks.fetchNextPage.mockClear();
    const { result, rerender } = renderHook(
      ({ enabled }) => useAgentIdentityCandidates({ enabled }),
      { initialProps: { enabled: true } },
    );
    expect(result.current.map((candidate) => candidate.title)).toEqual([
      "Build Agent",
      "Build Agent · Agent sign-in",
      "Release Agent",
      "Release Agent · Agent sign-in",
    ]);
    expect(mocks.fetchNextPage).toHaveBeenCalledTimes(1);
    await act(async () => {
      await Promise.resolve();
    });
    mocks.isFetchNextPageError = true;
    rerender({ enabled: true });
    expect(mocks.fetchNextPage).toHaveBeenCalledTimes(1);
    rerender({ enabled: false });
    expect(result.current).toEqual([]);
    expect(mocks.fetchNextPage).toHaveBeenCalledTimes(1);
    rerender({ enabled: true });
    expect(mocks.fetchNextPage).toHaveBeenCalledTimes(2);
  });

  it("does not offer the project-scoped alias in the org shell despite the request default", () => {
    mocks.projectSlug = "default";
    mocks.routeProjectSlug = undefined;
    mocks.queryData = {
      pages: [
        {
          items: [
            { id: "editable", name: "Worker", permissions: { write: true } },
          ],
        },
      ],
    };
    const { result, rerender } = renderHook(() =>
      useAgentIdentityCandidates({ enabled: true }),
    );
    expect(result.current.map((candidate) => candidate.id)).toEqual([
      "agent-identity:editable",
      "agent-sign-in:editable",
      "agent-mcp-sign-in:editable",
    ]);
    mocks.routeProjectSlug = "project-one";
    mocks.projectSlug = "project-one";
    rerender();
    expect(result.current.map((candidate) => candidate.id)).toContain(
      "agent-inference-access:editable",
    );
  });

  it("adds an inference-access alias only for editable agents and keeps names private", () => {
    mocks.queryData = {
      pages: [
        {
          items: [
            { id: "read_only", name: "Viewer", permissions: { write: false } },
          ],
        },
        {
          items: [
            { id: "editable", name: "Worker", permissions: { write: true } },
          ],
        },
      ],
    };
    const { result } = renderHook(() =>
      useAgentIdentityCandidates({ enabled: true }),
    );
    const aliases = result.current.filter((candidate) =>
      candidate.id.startsWith("agent-inference-access:"),
    );
    expect(aliases).toHaveLength(1);
    expect(aliases[0]).toMatchObject({
      title: "Worker · Permissions",
      keywords: expect.arrayContaining(["inference", "permissions"]),
    });
    void aliases[0]!.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/project-one/identities/agent%3Aeditable/permissions?range=30d&from=2025-01-01&to=2025-01-31",
    );
  });

  it("offers the MCP sign-in tab only for agents the reader can change", () => {
    mocks.queryData = {
      pages: [
        {
          items: [
            { id: "read_only", name: "Viewer", permissions: { write: false } },
            { id: "editable", name: "Worker", permissions: { write: true } },
          ],
        },
      ],
    };
    const { result } = renderHook(() =>
      useAgentIdentityCandidates({ enabled: true }),
    );
    const signIns = result.current.filter((candidate) =>
      candidate.id.startsWith("agent-mcp-sign-in:"),
    );
    expect(signIns).toHaveLength(1);
    expect(signIns[0]).toMatchObject({
      title: "Worker · MCP sign-in",
      kind: "person",
      keywords: expect.arrayContaining(["mcp", "reconnect"]),
    });
    void signIns[0]!.run("open");
    expect(mocks.navigate).toHaveBeenCalledWith(
      "/acme/projects/project-one/identities/agent%3Aeditable/mcp-sign-in?range=30d&from=2025-01-01&to=2025-01-31",
    );
  });
});
