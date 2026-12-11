import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import { MemoryRouter, useLocation, useNavigate } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConnectionLogsView, OwnAttemptsNotice } from "./ConnectionLogsView";
import type { AttemptFacets } from "./types";

const enabled = vi.hoisted(() => ({
  calls: [] as (boolean | undefined)[],
  sent: [] as {
    people: number;
    networks?: number;
    enabled: boolean | undefined;
  }[],
  refetched: [] as number[],
  logging: true,
  listScopes: [] as { providerId?: string; serverId?: string }[],
  peopleHidden: undefined as boolean | undefined,
  rows: [] as unknown[],
  appVersionsSent: [] as (string[] | undefined)[],
  listSent: [] as { people?: string[]; appVersions?: string[] }[],
  facets: undefined as unknown,
  lookedUp: [] as (string | null)[],
}));

vi.mock("./api", async (original) => ({
  ...(await original<object>()),
  useRangeClock: () => [new Date("2026-11-20T12:00:00Z"), vi.fn()],
  useAttemptCounts: (
    _scope: unknown,
    _window: unknown,
    filters: { people?: string[]; networks?: string[]; appVersions?: string[] },
    options?: { enabled?: boolean },
  ) => {
    const people = filters.people?.length ?? 0;
    if (options?.enabled !== false)
      enabled.appVersionsSent.push(filters.appVersions);
    enabled.calls.push(options?.enabled);
    enabled.sent.push({
      people,
      networks: filters.networks?.length ?? 0,
      enabled: options?.enabled,
    });
    return {
      data:
        options?.enabled === false
          ? undefined
          : {
              totalAttempts: enabled.rows.length,
              loggingEnabled: enabled.logging,
              viewerScope: "all",
              peopleHidden: enabled.peopleHidden,
              facets: enabled.facets,
            },
      isPlaceholderData: false,
      isFetching: false,
      isError: false,
      refetch: () => enabled.refetched.push(people),
    };
  },
  useConnectionAttempts: (
    scope: { providerId?: string; serverId?: string },
    _window: unknown,
    filters: { people?: string[]; networks?: string[]; appVersions?: string[] },
    options?: { enabled?: boolean },
  ) => ({
    ___: enabled.listScopes.push(scope),
    ____:
      options?.enabled !== false &&
      enabled.listSent.push({
        people: filters.people,
        appVersions: filters.appVersions,
      }),
    _: enabled.calls.push(options?.enabled),
    __: enabled.sent.push({
      people: filters.people?.length ?? 0,
      networks: filters.networks?.length ?? 0,
      enabled: options?.enabled,
    }),
    data:
      options?.enabled === false
        ? undefined
        : { pages: [{ attempts: enabled.rows }] },
    isPending: false,
    isError: false,
    isFetching: false,
    isPlaceholderData: false,
    hasNextPage: false,
    fetchNextPage: vi.fn(),
    refetch: () => enabled.refetched.push(filters.people?.length ?? 0),
  }),
  useAttemptHere: (reference: string | null) => {
    enabled.lookedUp.push(reference);
    return {
      query: { data: undefined, isFetching: false, refetch: vi.fn() },
      attempt: undefined,
      failed: false,
      isPending: false,
      retry: vi.fn(),
    };
  },
}));

vi.mock("../providers", () => ({
  useProjectProviders: () => ({ providers: [] }),
}));

vi.mock("./AttemptDetailSheet", () => ({ AttemptDetailSheet: () => null }));

vi.mock("@/components/require-scope", () => ({
  RequireScope: () => null,
}));

vi.mock("@gram/client/react-query/featuresSet.js", () => ({
  useFeaturesSetMutation: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));

vi.mock("@/contexts/Auth", async (original) => ({
  ...(await original<object>()),
  useOrganization: () => ({ id: "org_1", name: "Example" }),
}));

vi.mock("@/routes", () => ({
  useRoutes: () => ({
    mcpSessions: {
      provider: {
        connectionLogs: { href: (id: string) => `/p/${id}/connection-logs` },
      },
    },
  }),
}));

const router = vi.hoisted(() => ({
  navigate: (_: number) => {},
  search: "",
}));

/** Keeps the current query string and the router's navigate for the test. */
function UrlProbe() {
  router.search = useLocation().search;
  router.navigate = useNavigate() as (delta: number) => void;
  return null;
}

function renderLogs(
  url: string | string[],
  serverId?: string,
  serverNoun?: "server" | "gateway",
  initialIndex?: number,
) {
  render(
    <MemoryRouter
      initialEntries={Array.isArray(url) ? url : [url]}
      initialIndex={initialIndex}
    >
      <ConnectionLogsView
        providerId="provider_1"
        serverId={serverId}
        serverNoun={serverNoun}
      />
      <UrlProbe />
    </MemoryRouter>,
  );
}

const urlParams = () => new URLSearchParams(router.search);

function facets(overrides: Partial<AttemptFacets> = {}): AttemptFacets {
  return {
    outcomes: [],
    steps: [],
    servers: [],
    members: [],
    people: [],
    networks: [],
    apps: [],
    appVersions: [],
    reasons: [],
    services: [],
    ...overrides,
  };
}

describe("ConnectionLogsView on a server's tab", () => {
  afterEach(() => {
    cleanup();
    enabled.logging = true;
  });

  it("shows no server chip, reset or filter wording for the fixed server", () => {
    renderLogs("/?server=srv_other", "srv_1");
    expect(screen.queryByText(/srv_/)).toBeNull();
    expect(screen.queryByText(/^Server/)).toBeNull();
    expect(screen.queryByText("Reset filters")).toBeNull();
    expect(screen.getByText(/^No attempts in the/)).toBeTruthy();
    const open = screen.getByRole("link", {
      name: /Open in MCP Sign-in with this server/,
    });
    expect(open.getAttribute("href")).toBe(
      "/p/provider_1/connection-logs?server=srv_1",
    );
  });

  it("calls a gateway a gateway and links to its logs in MCP Sign-in", () => {
    renderLogs(
      "/?q=00000000-0000-4000-8000-000000000001",
      "gateway_1",
      "gateway",
    );
    expect(
      screen.getByText(
        "Reference search covers the last 30 days of this gateway.",
      ),
    ).toBeTruthy();
    expect(screen.queryByText(/this server/)).toBeNull();
    const open = screen.getByRole("link", {
      name: /Open in MCP Sign-in with this gateway/,
    });
    expect(open.getAttribute("href")).toBe(
      "/p/provider_1/connection-logs?q=00000000-0000-4000-8000-000000000001&server=gateway_1",
    );
  });

  it("reads one filtered server as the read's own server, so its managers see everyone's attempts", () => {
    enabled.listScopes = [];
    renderLogs("/?server=srv_1");
    expect(enabled.listScopes.at(-1)?.serverId).toBe("srv_1");
    cleanup();
    enabled.listScopes = [];
    renderLogs("/?server=srv_1,srv_2");
    expect(enabled.listScopes.at(-1)?.serverId).toBeUndefined();
  });

  it("still shows a server filter on the provider's own logs", () => {
    renderLogs("/?server=srv_other");
    expect(screen.getAllByText(/srv_other/).length).toBeGreaterThan(0);
    expect(screen.getByText("No attempts match these filters")).toBeTruthy();
  });

  it("does not send a link with more than 50 people", () => {
    enabled.sent = [];
    const people = Array.from({ length: 51 }, (_, i) => `user:u${i}`).join(",");
    renderLogs(`/?person=${encodeURIComponent(people)}`);
    expect(
      screen.getByText("Too many servers or people in this link"),
    ).toBeTruthy();
    const filtered = enabled.sent.filter((c) => c.people > 0);
    expect(filtered.length).toBeGreaterThan(0);
    expect(filtered.every((c) => c.enabled === false)).toBe(true);
    // Unfiltered options still load so each pick can be removed.
    expect(enabled.sent.some((c) => c.people === 0 && c.enabled)).toBe(true);
  });

  it("shows the logging gate for a link over the limit when logging is off", () => {
    enabled.logging = false;
    const people = Array.from({ length: 51 }, (_, i) => `user:u${i}`).join(",");
    renderLogs(`/?person=${encodeURIComponent(people)}`);
    expect(screen.getByText("Connection Logs needs logging")).toBeTruthy();
    expect(
      screen.queryByText("Too many servers or people in this link"),
    ).toBeNull();
  });

  it("sends a link with exactly 50 people", () => {
    enabled.sent = [];
    const people = Array.from({ length: 50 }, (_, i) => `user:u${i}`).join(",");
    renderLogs(`/?person=${encodeURIComponent(people)}`);
    expect(
      screen.queryByText("Too many servers or people in this link"),
    ).toBeNull();
    const filtered = enabled.sent.filter((c) => c.people === 50);
    expect(filtered.length).toBeGreaterThan(0);
    expect(filtered.some((c) => c.enabled === true)).toBe(true);
  });

  it("does not refetch a link with more than 50 people on Refresh", () => {
    enabled.refetched = [];
    const people = Array.from({ length: 51 }, (_, i) => `user:u${i}`).join(",");
    renderLogs(
      `/?from=2026-11-20T10:00:00.000Z&to=2026-11-20T11:00:00.000Z&person=${encodeURIComponent(people)}`,
    );
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    expect(enabled.refetched.every((n) => n === 0)).toBe(true);
  });

  it("ignores the server filter on a server's own tab, where it is not applied", () => {
    const servers = Array.from({ length: 51 }, (_, i) => `srv_${i}`).join(",");
    renderLogs(`/?server=${encodeURIComponent(servers)}`, "srv_1");
    expect(
      screen.queryByText("Too many servers or people in this link"),
    ).toBeNull();
  });
});

describe("ConnectionLogsView while people are hidden", () => {
  const NOTE = "People are hidden during support access.";
  const LINK = "/?person=user:a&network=net_1&outcome=failed";

  beforeEach(() => {
    enabled.sent = [];
  });
  afterEach(() => {
    cleanup();
    enabled.peopleHidden = undefined;
  });

  it("ignores person and network in a pasted link and says once that people are hidden", () => {
    enabled.peopleHidden = true;
    renderLogs(LINK);
    expect(enabled.sent.length).toBeGreaterThan(0);
    expect(enabled.sent.every((c) => c.people === 0 && c.networks === 0)).toBe(
      true,
    );
    expect(screen.getAllByText(NOTE)).toHaveLength(1);
    expect(screen.queryByText(/user:a/)).toBeNull();
    expect(screen.queryByText(/net_1/)).toBeNull();
    expect(screen.queryByText("All people")).toBeNull();
    expect(
      screen.getByPlaceholderText("Search reference or server"),
    ).toBeTruthy();
  });

  it("leaves the note to the page above it on a server's tab", () => {
    enabled.peopleHidden = true;
    render(
      <MemoryRouter initialEntries={["/"]}>
        <ConnectionLogsView
          providerId="provider_1"
          serverId="srv_1"
          peopleNoticeAbove
        />
      </MemoryRouter>,
    );
    expect(screen.queryByText(NOTE)).toBeNull();
    expect(screen.getByPlaceholderText("Search reference")).toBeTruthy();
  });

  it("keeps person and network filters for everyone else", () => {
    renderLogs(LINK);
    expect(enabled.sent.some((c) => c.people === 1 && c.networks === 1)).toBe(
      true,
    );
    expect(screen.queryByText(NOTE)).toBeNull();
    expect(screen.getAllByText(/user:a/).length).toBeGreaterThan(0);
    expect(
      screen.getByPlaceholderText("Search reference, person or server"),
    ).toBeTruthy();
  });
});

describe("ConnectionLogsView app version filter", () => {
  afterEach(() => {
    cleanup();
    enabled.appVersionsSent = [];
  });

  it("drops a linked version of another app from the URL and never sends it", () => {
    renderLogs("/?app=claude-code&appVersion=cursor%401.2&outcome=failed");
    const params = urlParams();
    expect(params.get("appVersion")).toBeNull();
    expect(params.get("app")).toBe("claude-code");
    expect(params.get("outcome")).toBe("failed");
    expect(enabled.appVersionsSent.length).toBeGreaterThan(0);
    expect(enabled.appVersionsSent.flat()).not.toContain("cursor@1.2");
    expect(enabled.listSent.length).toBeGreaterThan(0);
    expect(enabled.listSent.flatMap((c) => c.appVersions ?? [])).not.toContain(
      "cursor@1.2",
    );
  });

  it("keeps a linked version of the chosen app, or a version with no app", () => {
    renderLogs("/?app=cursor&appVersion=cursor%401.2");
    expect(urlParams().get("appVersion")).toBe("cursor@1.2");
    expect(enabled.appVersionsSent).toContainEqual(["cursor@1.2"]);
    cleanup();
    renderLogs("/?appVersion=cursor%401.2");
    expect(urlParams().get("appVersion")).toBe("cursor@1.2");
  });

  it("clears the version with the app when the app chip is removed", () => {
    renderLogs("/?app=cursor&appVersion=cursor%401.2");
    fireEvent.click(screen.getByRole("button", { name: /^Remove App:/ }));
    const params = urlParams();
    expect(params.get("app")).toBeNull();
    expect(params.get("appVersion")).toBeNull();
  });

  it("checks each history entry on back and forward", () => {
    renderLogs(
      [
        "/?app=cursor&appVersion=cursor%401.2",
        "/?app=claude-code&appVersion=cursor%401.2",
      ],
      undefined,
      undefined,
      0,
    );
    expect(urlParams().get("appVersion")).toBe("cursor@1.2");
    act(() => router.navigate(1));
    expect(urlParams().get("app")).toBe("claude-code");
    expect(urlParams().get("appVersion")).toBeNull();
    act(() => router.navigate(-1));
    expect(urlParams().get("app")).toBe("cursor");
    expect(urlParams().get("appVersion")).toBe("cursor@1.2");
  });
});

describe("ConnectionLogsView reference search", () => {
  afterEach(() => {
    cleanup();
    enabled.facets = undefined;
    enabled.lookedUp = [];
  });

  it("asks for the whole reference instead of saying no attempts match", () => {
    enabled.facets = facets({
      people: [{ value: "user:u1", label: "Alex Example", attempts: 2 }],
    });
    renderLogs("/?q=3f9a12bc");
    expect(screen.getByText("Search needs the whole reference")).toBeTruthy();
    expect(
      screen.getByText(
        "Search finds an attempt by its full reference. Paste all of it from the app's error.",
      ),
    ).toBeTruthy();
    expect(screen.queryByText("No attempts match these filters")).toBeNull();
    expect(screen.queryByText("0 attempts")).toBeNull();
  });

  it("still searches names that look like a reference", () => {
    enabled.facets = facets({
      people: [{ value: "user:u1", label: "Dade Example", attempts: 2 }],
    });
    enabled.listSent = [];
    renderLogs("/?q=dade");
    expect(screen.queryByText("Search needs the whole reference")).toBeNull();
    expect(enabled.listSent.at(-1)?.people).toEqual(["user:u1"]);
  });

  it("says nothing matches for other text", () => {
    enabled.facets = facets();
    renderLogs("/?q=nobody");
    expect(screen.getByText("No attempts match these filters")).toBeTruthy();
  });

  it("looks up a whole reference pasted with its label, quotes or a period, or without dashes", () => {
    for (const pasted of [
      "Reference: 00000000-0000-4000-8000-000000000001",
      "“00000000-0000-4000-8000-000000000001”.",
      "“Reference: 00000000-0000-4000-8000-000000000001”.",
      "00000000000040008000000000000001",
    ]) {
      enabled.lookedUp = [];
      renderLogs(`/?q=${encodeURIComponent(pasted)}`);
      expect(enabled.lookedUp).toContain(
        "00000000-0000-4000-8000-000000000001",
      );
      cleanup();
    }
  });

  it("asks for the whole reference for a short hex start", () => {
    enabled.facets = facets();
    renderLogs("/?q=3f9");
    expect(screen.getByText("Search needs the whole reference")).toBeTruthy();
  });
});

describe("OwnAttemptsNotice", () => {
  it("names the permission that shows everyone's attempts, with no request action", () => {
    render(<OwnAttemptsNotice />);
    expect(
      screen.getByText(
        "You see only your own connection attempts. To see everyone's, ask an admin for Manage MCP servers on this project.",
      ),
    ).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
  });
});
