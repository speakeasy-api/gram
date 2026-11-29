import { waitForHookState as waitFor } from "@/test/waitForHookState";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { prefilter, rank } from "../ranker";
import { useMcpSignInCandidates } from "./useMcpSignInCandidates";

const mocks = vi.hoisted(() => ({
  organization: { id: "org-one", slug: "one" },
  project: { id: "project-one", slug: "default" },
  health: "off",
  loadPage: vi.fn(),
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => mocks.organization,
  useProject: () => mocks.project,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({}),
  useSlugs: () => ({
    orgSlug: mocks.organization.slug,
    projectSlug: mocks.project.slug,
  }),
}));
vi.mock("@/pages/mcp-sessions/connection-health/flag", () => ({
  useConnectionHealthFlag: () => mocks.health,
}));
vi.mock("@gram/client/react-query/userSessionIssuers.js", () => ({
  buildUserSessionIssuersInfiniteQuery: (
    _sdk: unknown,
    { gramProject }: { gramProject: string },
  ) => ({
    queryKey: ["issuers", gramProject],
    queryFn: ({ pageParam }: { pageParam?: string }) =>
      mocks.loadPage(gramProject, pageParam),
  }),
}));

const inherited = {
  id: "inherited",
  slug: "Inherited provider",
  organizationId: "org-one",
  projectId: "",
};
const local = {
  id: "local",
  slug: "Later-page provider",
  organizationId: "",
  projectId: "project-one",
};
function page(items: Array<typeof inherited>, next?: string) {
  return { result: { items }, "~next": next };
}
function setup(initialProps = { enabled: true, canReadSettings: true }) {
  const client = new QueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>{children}</MemoryRouter>
    </QueryClientProvider>
  );
  const hook = renderHook(
    (props: typeof initialProps) => {
      const candidates = useMcpSignInCandidates(props);
      const { pathname, hash } = useLocation();
      return { candidates, destination: pathname + hash };
    },
    { wrapper, initialProps },
  );
  return { ...hook, client };
}

beforeEach(() => {
  mocks.organization = { id: "org-one", slug: "one" };
  mocks.project = { id: "project-one", slug: "default" };
  mocks.health = "off";
  mocks.loadPage.mockReset().mockResolvedValue(page([inherited]));
});

describe("MCP sign-in Command K candidates", () => {
  it("indexes a later page by name and opens its exact settings anchor", async () => {
    mocks.loadPage
      .mockResolvedValueOnce(page([inherited], "next"))
      .mockResolvedValueOnce(page([local]));
    const { result } = setup();
    await waitFor(() => expect(result.current.candidates).toHaveLength(4));
    expect(mocks.loadPage.mock.calls).toEqual([
      ["default", undefined],
      ["default", "next"],
    ]);
    const named = rank(prefilter(local.slug, result.current.candidates))[0]
      ?.candidate;
    expect(named?.id).toBe("mcp-sign-in:local");
    expect(
      rank(prefilter("Allowed redirect hosts", result.current.candidates))[0]
        ?.candidate.title,
    ).toBe("Allowed redirect hosts");
    const redirectHosts = rank(
      prefilter(
        "Allowed redirect hosts Later-page provider",
        result.current.candidates,
      ),
    )[0]?.candidate;
    expect(redirectHosts).toMatchObject({
      id: "mcp-sign-in:local:allowed-redirect-hosts",
      title: "Allowed redirect hosts",
    });
    act(() => {
      void redirectHosts?.run("open");
    });
    expect(result.current.destination).toBe(
      "/one/projects/default/mcp-sessions/local/settings#allowed-redirect-hosts",
    );
  });

  it.each([
    ["on", "/overview"],
    ["off", "/connections"],
    ["pending", ""],
  ])(
    "opens the named provider landing with connection health %s",
    async (health, suffix) => {
      mocks.health = health;
      const { result } = setup({ enabled: true, canReadSettings: false });
      await waitFor(() => expect(result.current.candidates).toHaveLength(1));
      act(() => {
        void result.current.candidates[0]?.run("open");
      });
      expect(result.current.destination).toBe(
        `/one/projects/default/mcp-sessions/inherited${suffix}`,
      );
    },
  );

  it("isolates tenants with the same project slug, and excludes sibling project issuers", async () => {
    const otherTenant = {
      ...inherited,
      id: "other",
      organizationId: "org-two",
    };
    mocks.loadPage
      .mockResolvedValueOnce(page([inherited, local, otherTenant]))
      .mockResolvedValueOnce(page([inherited, local, otherTenant]));
    const { result, rerender } = setup();
    await waitFor(() =>
      expect(result.current.candidates.map(({ id }) => id)).toEqual([
        "mcp-sign-in:inherited",
        "mcp-sign-in:inherited:allowed-redirect-hosts",
        "mcp-sign-in:local",
        "mcp-sign-in:local:allowed-redirect-hosts",
      ]),
    );
    mocks.organization = { id: "org-two", slug: "two" };
    mocks.project = { id: "project-two", slug: "default" };
    rerender({ enabled: true, canReadSettings: true });
    expect(result.current.candidates).toEqual([]);
    await waitFor(() =>
      expect(result.current.candidates.map(({ id }) => id)).toEqual([
        "mcp-sign-in:other",
        "mcp-sign-in:other:allowed-redirect-hosts",
      ]),
    );
    act(() => {
      void result.current.candidates[1]?.run("open");
    });
    expect(result.current.destination).toBe(
      "/two/projects/default/mcp-sessions/other/settings#allowed-redirect-hosts",
    );
  });

  it("uses the current project's link for an inherited issuer after a sibling project switch", async () => {
    const { result, rerender } = setup();
    await waitFor(() => expect(result.current.candidates).toHaveLength(2));
    mocks.project = { id: "project-sibling", slug: "sibling" };
    rerender({ enabled: true, canReadSettings: true });
    expect(result.current.candidates).toEqual([]);
    await waitFor(() => expect(result.current.candidates).toHaveLength(2));
    expect(mocks.loadPage).toHaveBeenLastCalledWith("sibling", undefined);
    act(() => {
      void result.current.candidates[1]?.run("open");
    });
    expect(result.current.destination).toBe(
      "/one/projects/sibling/mcp-sessions/inherited/settings#allowed-redirect-hosts",
    );
  });

  it("does not fetch when disabled or keep retrying a failed later page", async () => {
    mocks.loadPage
      .mockResolvedValueOnce(page([inherited], "next"))
      .mockRejectedValue(new Error("list failed"));
    const { client, result, rerender } = setup({
      enabled: false,
      canReadSettings: true,
    });
    expect(mocks.loadPage).not.toHaveBeenCalled();
    rerender({ enabled: true, canReadSettings: true });
    const key = ["issuers", "default", "org-one", "project-one"];
    await waitFor(() =>
      expect(client.getQueryState(key)).toMatchObject({
        fetchStatus: "idle",
        status: "error",
      }),
    );
    expect(result.current.candidates).toHaveLength(2);
    rerender({ enabled: true, canReadSettings: false });
    expect(result.current.candidates.map(({ id }) => id)).toEqual([
      "mcp-sign-in:inherited",
    ]);
    rerender({ enabled: false, canReadSettings: false });
    expect(result.current.candidates).toEqual([]);
    expect(mocks.loadPage).toHaveBeenCalledTimes(2);
  });
});
