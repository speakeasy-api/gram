import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { waitForHookState } from "@/test/waitForHookState";
import { useServerGateways } from "./useServerGateways";

type Member = { mcpServerId: string };
const api = vi.hoisted(() => ({
  gateways: {
    data: undefined as unknown,
    isLoading: false,
    isError: false,
  },
  endpoints: {
    data: undefined as unknown,
    isLoading: false,
    isError: false,
  },
  listRequests: [] as Array<{ gramProject?: string; enabled?: boolean }>,
  listStaleTimes: [] as Array<number | undefined>,
  // Each gateway's member list, answered when the test says so.
  members: new Map<string, () => Promise<{ members: Member[] }>>(),
  memberRequests: [] as Array<{ metaMcpServerId: string; gramProject: string }>,
}));
vi.mock("@/contexts/Sdk", () => ({ useSdkClient: () => ({}) }));
vi.mock("@gram/client/react-query/metaMcpServers.js", () => ({
  useMetaMcpServers: (
    request: { gramProject?: string },
    _security: unknown,
    options: { enabled?: boolean; staleTime?: number },
  ) => {
    api.listRequests.push({ ...request, enabled: options.enabled });
    api.listStaleTimes.push(options.staleTime);
    return api.gateways;
  },
}));
vi.mock("@gram/client/react-query/mcpEndpoints.js", () => ({
  useMcpEndpoints: () => api.endpoints,
}));
vi.mock("@gram/client/react-query/metaMcpMembers.core.js", () => ({
  buildMetaMcpMembersQuery: (
    _client: unknown,
    request: { metaMcpServerId: string; gramProject: string },
  ) => ({
    queryKey: ["members", request.gramProject, request.metaMcpServerId],
    queryFn: () => {
      api.memberRequests.push(request);
      const answer = api.members.get(request.metaMcpServerId);
      return answer ? answer() : Promise.reject(new Error("forbidden"));
    },
  }),
}));

afterEach(() => {
  cleanup();
  api.gateways = { data: undefined, isLoading: false, isError: false };
  api.endpoints = { data: undefined, isLoading: false, isError: false };
  api.listRequests = [];
  api.listStaleTimes = [];
  api.members.clear();
  api.memberRequests = [];
});

const gateway = (id: string, name: string, extra: object = {}) => ({
  id,
  name,
  visibility: "private",
  networkAccessMode: "public_only",
  ...extra,
});
const endpoint = (id: string, target: object) => ({
  id,
  slug: id,
  isDomainRoot: false,
  ...target,
});

function render(projectSlug = "project", client = new QueryClient()) {
  return renderHook(() => useServerGateways(projectSlug), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
}

it("lists each gateway under the servers it serves, with the gateway's own endpoints", async () => {
  api.gateways.data = {
    metaMcpServers: [
      gateway("gateway_support", "Support"),
      gateway("gateway_engineering", "Engineering"),
    ],
  };
  api.endpoints.data = {
    mcpEndpoints: [
      endpoint("engineering", { metaMcpServerId: "gateway_engineering" }),
      endpoint("linear", { mcpServerId: "server_linear" }),
    ],
  };
  api.members.set("gateway_engineering", () =>
    Promise.resolve({
      members: [
        { mcpServerId: "server_linear" },
        { mcpServerId: "server_github" },
      ],
    }),
  );
  api.members.set("gateway_support", () =>
    Promise.resolve({ members: [{ mcpServerId: "server_linear" }] }),
  );

  const { result } = render("other-project");
  await waitForHookState(() =>
    expect(result.current.get("server_linear")).toHaveLength(2),
  );

  // By name, whatever order the gateways were listed in.
  expect(
    result.current.get("server_linear")?.map((entry) => entry.name),
  ).toEqual(["Engineering", "Support"]);
  expect(result.current.get("server_linear")?.[0]?.endpoints).toEqual([
    endpoint("engineering", { metaMcpServerId: "gateway_engineering" }),
  ]);
  expect(
    result.current.get("server_github")?.map((entry) => entry.name),
  ).toEqual(["Engineering"]);
  expect(result.current.has("server_notion")).toBe(false);
  // Read in the server's project, not the page's.
  expect(api.listRequests.at(-1)).toEqual({
    gramProject: "other-project",
    enabled: true,
  });
  expect(api.memberRequests).toContainEqual({
    metaMcpServerId: "gateway_engineering",
    gramProject: "other-project",
  });
});

it("adds a gateway to its servers once its members are read", async () => {
  api.gateways.data = {
    metaMcpServers: [gateway("gateway_engineering", "Engineering")],
  };
  let answer: (value: { members: Member[] }) => void = () => {};
  api.members.set(
    "gateway_engineering",
    () =>
      new Promise((resolve) => {
        answer = resolve;
      }),
  );

  const { result } = render();
  await waitForHookState(() => expect(api.memberRequests).toHaveLength(1));
  expect(result.current.size).toBe(0);

  answer({ members: [{ mcpServerId: "server_linear" }] });
  await waitForHookState(() =>
    expect(result.current.get("server_linear")).toHaveLength(1),
  );
});

it("does not ask about a gateway that is disabled or has no members", async () => {
  api.gateways.data = {
    metaMcpServers: [
      gateway("gateway_off", "Off", { visibility: "disabled" }),
      gateway("gateway_empty", "Empty", { memberCount: 0 }),
      gateway("gateway_engineering", "Engineering"),
    ],
  };
  api.members.set("gateway_engineering", () =>
    Promise.resolve({ members: [{ mcpServerId: "server_linear" }] }),
  );

  const { result } = render();
  await waitForHookState(() =>
    expect(result.current.has("server_linear")).toBe(true),
  );

  // Only the gateway that could serve something was asked about.
  expect(api.memberRequests.map((request) => request.metaMcpServerId)).toEqual([
    "gateway_engineering",
  ]);
});

it("shows nothing for gateways the viewer may not read", () => {
  api.gateways = { data: undefined, isLoading: false, isError: true };

  const { result } = render();

  expect(result.current.size).toBe(0);
  expect(api.memberRequests).toEqual([]);
});

it("leaves out a gateway whose members cannot be read, and keeps the rest", async () => {
  api.gateways.data = {
    metaMcpServers: [
      gateway("gateway_engineering", "Engineering"),
      gateway("gateway_hidden", "Hidden"),
    ],
  };
  api.members.set("gateway_engineering", () =>
    Promise.resolve({ members: [{ mcpServerId: "server_linear" }] }),
  );

  const { result } = render();
  await waitForHookState(() => {
    expect(api.memberRequests).toHaveLength(2);
    expect(result.current.has("server_linear")).toBe(true);
  });

  expect(
    result.current.get("server_linear")?.map((entry) => entry.name),
  ).toEqual(["Engineering"]);
});

it("drops a gateway once a later read of its members is refused", async () => {
  api.gateways.data = {
    metaMcpServers: [gateway("gateway_engineering", "Engineering")],
  };
  api.members.set("gateway_engineering", () =>
    Promise.resolve({ members: [{ mcpServerId: "server_linear" }] }),
  );
  const client = new QueryClient();
  const { result } = render("project", client);
  await waitForHookState(() =>
    expect(result.current.has("server_linear")).toBe(true),
  );

  // The viewer loses access: the next read is refused, and the answer the
  // cache still holds is no longer theirs to see.
  api.members.delete("gateway_engineering");
  await client.invalidateQueries({ queryKey: ["members"] });

  await waitForHookState(() =>
    expect(result.current.has("server_linear")).toBe(false),
  );
});

it("drops every gateway once a later read of the list or the endpoints is refused", async () => {
  const listed = {
    metaMcpServers: [gateway("gateway_engineering", "Engineering")],
  };
  api.gateways.data = listed;
  api.endpoints.data = {
    mcpEndpoints: [
      endpoint("engineering", { metaMcpServerId: "gateway_engineering" }),
    ],
  };
  api.members.set("gateway_engineering", () =>
    Promise.resolve({ members: [{ mcpServerId: "server_linear" }] }),
  );
  const { result, rerender } = render();
  await waitForHookState(() =>
    expect(result.current.get("server_linear")?.[0]?.endpoints).toHaveLength(1),
  );

  // A refused refetch keeps the data it had and reports the error.
  api.endpoints = { ...api.endpoints, isError: true };
  rerender();
  expect(result.current.get("server_linear")?.[0]?.endpoints).toEqual([]);

  api.gateways = { data: listed, isLoading: false, isError: true };
  rerender();
  expect(result.current.size).toBe(0);
});

it("reads the gateway list fresh, so a gateway's first member is not missed", () => {
  render();

  // A cached list could still say a gateway is empty and skip its members.
  expect(api.listStaleTimes.at(-1)).toBe(0);
});

it("asks nothing for a server with no project", () => {
  const { result } = render("");

  expect(api.listRequests.at(-1)?.enabled).toBe(false);
  expect(result.current.size).toBe(0);
});
