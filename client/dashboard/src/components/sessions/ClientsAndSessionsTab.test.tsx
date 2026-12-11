import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { ClientsAndSessionsTab } from "./ClientsAndSessionsTab";

const {
  useUserSessionClientsInfinite,
  useUserSessionsInfinite,
  invalidateAllUserSessionClients,
  revokeSessionMutate,
  batchBadgesMutate,
  listAgents,
  healthFlag,
} = vi.hoisted(() => ({
  healthFlag: { value: "off" as "pending" | "on" | "off" },
  useUserSessionClientsInfinite: vi.fn(),
  useUserSessionsInfinite: vi.fn(),
  invalidateAllUserSessionClients: vi.fn(),
  revokeSessionMutate: vi.fn(),
  batchBadgesMutate: vi.fn(),
  listAgents: vi.fn(),
}));

vi.mock("@/pages/mcp-sessions/connection-health/flag", () => ({
  useConnectionHealthFlag: () => healthFlag.value,
}));

const connectionAccess = vi.hoisted(() => ({
  value: "all" as "pending" | "none" | "own" | "all",
}));
vi.mock("@/pages/mcp-sessions/connection-health/access", async (original) => ({
  ...(await original<object>()),
  useConnectionHealthAccess: () => connectionAccess.value,
}));

vi.mock(
  "@/pages/mcp-sessions/connection-health/ServerConnectionHealth",
  async (importOriginal) => ({
    ...(await importOriginal<object>()),
    ServerConnectionHealth: ({
      providerId,
      serverId,
    }: {
      providerId: string;
      serverId: string;
    }) => <div data-testid="server-health">{`${providerId}:${serverId}`}</div>,
  }),
);

vi.mock("@gram/client/react-query/userSessionClients.js", () => ({
  useUserSessionClientsInfinite: (...args: unknown[]) =>
    useUserSessionClientsInfinite(...args),
  invalidateAllUserSessionClients: (...args: unknown[]) =>
    invalidateAllUserSessionClients(...args),
}));

vi.mock("@gram/client/react-query/userSessions.js", () => ({
  useUserSessionsInfinite: (...args: unknown[]) =>
    useUserSessionsInfinite(...args),
  invalidateAllUserSessions: vi.fn(),
}));

// The revoke dialogs are mounted (closed) by every row, and their mutation
// hooks reach for the SDK context that only GramProvider supplies.
vi.mock("@gram/client/react-query/revokeUserSessionClient.js", () => ({
  useRevokeUserSessionClientMutation: () => ({
    mutate: (_vars: unknown, opts?: { onSuccess?: () => void }) =>
      opts?.onSuccess?.(),
    isPending: false,
  }),
}));

vi.mock("@gram/client/react-query/revokeUserSession.js", () => ({
  useRevokeUserSessionMutation: () => ({
    mutate: (...args: unknown[]) => revokeSessionMutate(...args),
    isPending: false,
  }),
}));

// Radix's dropdown does not open under happy-dom's pointer-event model, so
// the action menu is stubbed to plain buttons. The behaviour under test is the
// tab's filter wiring, not Radix.
vi.mock("@/components/ui/MoreActions", () => ({
  MoreActions: ({
    actions,
  }: {
    actions: { label: string; onClick: () => void }[];
  }) => (
    <>
      {actions.map((action) => (
        <button key={action.label} onClick={action.onClick}>
          {action.label}
        </button>
      ))}
    </>
  ),
}));

vi.mock("@/hooks/useKillswitchAccess", () => ({
  useKillswitchAccess: () => ({
    canAccess: true,
    isLoading: false,
    reason: "allowed",
  }),
}));

vi.mock("@gram/client/react-query/batchKillswitchUserBadges.js", () => ({
  useBatchKillswitchUserBadgesMutation: () => ({
    mutateAsync: batchBadgesMutate,
  }),
}));

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasScope: () => true, hasAnyScope: () => true }),
}));

// Reaches for the org route helpers and the PostHog flag context, neither of
// which this test mounts. Its own gating is covered in
// ViewOrgSessionsButton.test.tsx.
vi.mock("./ViewOrgSessionsButton", () => ({
  ViewOrgSessionsButton: () => null,
}));

// The chain row mounts a (closed) session revoke dialog per connection; its
// mutation hook reaches for SDK context this test does not provide.
vi.mock("./RevokeSessionDialog", () => ({
  RevokeSessionDialog: ({
    open,
    onRevoked,
  }: {
    open: boolean;
    onRevoked: () => void;
  }) =>
    open ? <button onClick={onRevoked}>Confirm session revoke</button> : null,
}));

vi.mock("./RevokeClientDialog", () => ({
  RevokeClientDialog: ({
    open,
    onRevoked,
  }: {
    open: boolean;
    onRevoked: () => void;
  }) => (open ? <button onClick={onRevoked}>Confirm revoke</button> : null),
}));

// Keep the real session-agent query/resolution hooks; stub only their API boundary.
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({ agents: { list: listAgents } }),
  useProjectSlugForRequests: () => "project-1",
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project-1" }),
}));

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-1" }),
  useProject: () => ({ id: "project-1", slug: "project-1" }),
  useSession: () => ({
    session: "session-1",
    user: { id: "user-1" },
    organization: { id: "org-1" },
  }),
}));

function client(overrides: Record<string, unknown>) {
  return {
    id: "client-1",
    userSessionIssuerId: "issuer-1",
    clientId: "abc123",
    clientName: "Test Client",
    redirectUris: [],
    clientIdIssuedAt: new Date("2026-01-01T00:00:00Z"),
    createdAt: new Date("2026-01-01T00:00:00Z"),
    updatedAt: new Date("2026-01-01T00:00:00Z"),
    activeSessionCount: 0,
    ...overrides,
  };
}

function session(overrides: Record<string, unknown>) {
  return {
    id: "session-1",
    userSessionIssuerId: "issuer-1",
    userSessionClientId: "client-1",
    issuerSlug: "the-server",
    jti: "jti-1",
    subjectUrn: "user:u1",
    subjectType: "user",
    subjectDisplayName: "Ada Lovelace",
    clientName: "Test Client",
    expiresAt: new Date("2027-01-01T00:00:00Z"),
    refreshExpiresAt: new Date("2027-01-01T00:00:00Z"),
    createdAt: new Date("2026-01-01T00:00:00Z"),
    updatedAt: new Date("2026-01-01T00:00:00Z"),
    ...overrides,
  };
}

function queryResult(
  items: unknown[],
  overrides: Record<string, unknown> = {},
) {
  return {
    data: { pages: [{ result: { items } }] },
    isPending: false,
    isError: false,
    hasNextPage: false,
    fetchNextPage: vi.fn(),
    isFetchingNextPage: false,
    refetch: vi.fn(),
    ...overrides,
  };
}

// The app mounts one TooltipProvider at the root (see App.tsx); the source
// badge relies on it, so tests supply their own rather than adding a nested
// provider to the component.
function wrap(ui: React.ReactElement, initialEntries: string[] = ["/"]) {
  // The tab invalidates session queries after a revoke, so it needs a real
  // QueryClient; readable-agent queries also exercise this real cache.
  return (
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={initialEntries}>
        <TooltipProvider>{ui}</TooltipProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

function renderTab(ui: React.ReactElement, initialEntries?: string[]) {
  return render(wrap(ui, initialEntries));
}

describe("ClientsAndSessionsTab", () => {
  beforeEach(() => {
    listAgents.mockResolvedValue([{ result: { items: [] } }]);
    useUserSessionsInfinite.mockReturnValue(queryResult([]));
    useUserSessionClientsInfinite.mockReturnValue(queryResult([]));
    batchBadgesMutate.mockResolvedValue({
      badges: [
        {
          userId: "u1",
          affected: true,
          affectedNow: true,
          scheduled: false,
        },
      ],
    });
  });

  afterEach(() => {
    cleanup();
    vi.clearAllMocks();
    healthFlag.value = "off";
    connectionAccess.value = "all";
  });

  it("shows connection health for the server when the flag is on", () => {
    healthFlag.value = "on";
    renderTab(
      <ClientsAndSessionsTab
        issuerId="issuer-1"
        originatingMcpServerId="srv-1"
      />,
    );

    expect(screen.getByTestId("server-health").textContent).toBe(
      "issuer-1:srv-1",
    );
    expect(useUserSessionsInfinite).not.toHaveBeenCalled();
  });

  it.each(["off", "pending"] as const)(
    "lists sessions without connection health when the flag is %s",
    (value) => {
      healthFlag.value = value;
      renderTab(
        <ClientsAndSessionsTab
          issuerId="issuer-1"
          originatingMcpServerId="srv-1"
        />,
      );

      expect(screen.queryByTestId("server-health")).toBeNull();
      expect(useUserSessionsInfinite).toHaveBeenCalled();
    },
  );

  it.each(["none", "pending"] as const)(
    "lists sessions without connection health when the member's access is %s",
    (value) => {
      healthFlag.value = "on";
      connectionAccess.value = value;
      renderTab(
        <ClientsAndSessionsTab
          issuerId="issuer-1"
          originatingMcpServerId="srv-1"
        />,
      );

      expect(screen.queryByTestId("server-health")).toBeNull();
      expect(useUserSessionsInfinite).toHaveBeenCalled();
    },
  );

  it("shows connection health to a member who reads only their own connections", () => {
    healthFlag.value = "on";
    connectionAccess.value = "own";
    renderTab(
      <ClientsAndSessionsTab
        issuerId="issuer-1"
        originatingMcpServerId="srv-1"
      />,
    );

    expect(screen.getByTestId("server-health")).toBeTruthy();
  });

  it("explains why there is nothing to show when no issuer is attached", () => {
    renderTab(<ClientsAndSessionsTab issuerId={undefined} />);

    expect(screen.getByText(/Turn on sign-in/i)).toBeDefined();
    // Without an issuer to scope to, the listing endpoints would fall back to
    // the whole project, so both queries have to be disabled rather than
    // merely unrendered.
    expect(useUserSessionClientsInfinite).toHaveBeenCalledWith(
      expect.anything(),
      undefined,
      expect.objectContaining({ enabled: false }),
    );
    expect(useUserSessionsInfinite).toHaveBeenCalledWith(
      expect.anything(),
      undefined,
      expect.objectContaining({ enabled: false }),
    );
  });

  it("reads a connection as one chain: client, server, then upstream", () => {
    // The whole point of the surface. A sessions table shows the inbound half
    // and leaves an admin unable to see what Speakeasy reaches on the subject's
    // behalf.
    useUserSessionsInfinite.mockReturnValue(
      queryResult([
        session({
          upstreams: [
            {
              remoteSessionId: "remote-1",
              remoteSessionClientId: "rclient-1",
              remoteSessionIssuerId: "rissuer-1",
              issuerSlug: "mcp.linear.app",
              hasRefreshToken: true,
              autoRefresh: false,
              scopes: [],
            },
          ],
        }),
      ]),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    // The row names the person and tallies what they reach; opening it names
    // the client on the other side of the inbound leg. The server itself is
    // not repeated — this tab is already scoped to one.
    expect(screen.getByText(/1 provider/)).toBeDefined();

    // Not the person's name — that is a link to their profile now, so the
    // row is opened from anywhere else on it.
    fireEvent.click(screen.getByRole("button", { expanded: false }));

    expect(screen.getAllByText("Test Client").length).toBeGreaterThan(0);
  });

  it("says so when a connection reaches no upstream at all", () => {
    // Distinct from a missing value: reaching only Speakeasy-native tools is a real
    // state, and a blank would read as data we failed to load.
    useUserSessionsInfinite.mockReturnValue(
      queryResult([session({ upstreams: [] })]),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    expect(screen.getByText(/no Authorization Servers/)).toBeDefined();
  });

  it("groups connections by person and can regroup by provider", () => {
    useUserSessionsInfinite.mockReturnValue(
      queryResult([
        session({ id: "s1", subjectDisplayName: "Ada Lovelace" }),
        session({
          id: "s2",
          subjectUrn: "user:u2",
          subjectDisplayName: "Grace Hopper",
        }),
      ]),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    expect(screen.getByText("Ada Lovelace")).toBeDefined();
    expect(screen.getByText("Grace Hopper")).toBeDefined();

    fireEvent.click(screen.getByText("Provider"));

    // Neither session has an upstream, so both file under the same group and
    // the person headings give way to it.
    expect(screen.getByText("No Authorization Server")).toBeDefined();
  });

  it("flags a connection whose upstream has lost its refresh grant", () => {
    // The inbound leg is healthy here. Only the upstream is broken, which is
    // exactly the case the old sessions-only table could not express.
    useUserSessionsInfinite.mockReturnValue(
      queryResult([
        session({
          upstreams: [
            {
              remoteSessionId: "remote-1",
              remoteSessionClientId: "rclient-1",
              remoteSessionIssuerId: "rissuer-1",
              issuerSlug: "mcp.linear.app",
              hasRefreshToken: false,
              accessExpiresAt: new Date("2020-01-01T00:00:00Z"),
              autoRefresh: false,
              scopes: [],
            },
          ],
        }),
      ]),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    expect(screen.getByText("Needs re-auth")).toBeDefined();
  });

  it("batches deduplicated people once and links status/actions to the exact user", async () => {
    useUserSessionsInfinite.mockReturnValue(
      queryResult([session({ id: "session-1" }), session({ id: "session-2" })]),
    );

    renderTab(
      <ClientsAndSessionsTab
        issuerId="issuer-1"
        originatingMcpServerId="mcp-server-1"
      />,
    );

    await vi.waitFor(() => expect(batchBadgesMutate).toHaveBeenCalledTimes(1));
    expect(batchBadgesMutate.mock.calls[0]?.[0]).toMatchObject({
      request: {
        killswitchBatchUserBadgesRequest: { userIds: ["u1"] },
      },
    });
    expect(
      (
        await screen.findByRole("link", { name: /Killswitch active/ })
      ).getAttribute("href"),
    ).toBe("/org/projects/project-1/identities/user%3Au1/access");
    expect(screen.getByText("View killswitches")).toBeDefined();
    fireEvent.click(screen.getByText("New killswitch…"));
    expect(revokeSessionMutate).not.toHaveBeenCalled();
    fireEvent.click(screen.getByText("Revoke all connections"));
    expect(
      screen
        .getByRole("link", { name: "New killswitch…" })
        .getAttribute("href"),
    ).toBe(
      "/org/projects/project-1/identities/user%3Au1/access?create=1&createCapability=mcp_tool_calls&originServer=mcp-server-1",
    );
  });

  it("batches only people revealed under an expanded agent", async () => {
    useUserSessionsInfinite.mockReturnValue(queryResult([session({})]));
    useUserSessionClientsInfinite.mockReturnValue(
      queryResult([client({ clientName: "Visible Agent" })]),
    );

    renderTab(
      <ClientsAndSessionsTab
        issuerId="issuer-1"
        originatingMcpServerId="mcp-server-1"
      />,
    );
    fireEvent.click(screen.getByText("Agent"));
    batchBadgesMutate.mockClear();

    expect(batchBadgesMutate).not.toHaveBeenCalled();
    fireEvent.click(screen.getByText("Visible Agent"));

    await vi.waitFor(() => expect(batchBadgesMutate).toHaveBeenCalledTimes(1));
    expect(batchBadgesMutate.mock.calls[0]?.[0]).toMatchObject({
      request: {
        killswitchBatchUserBadgesRequest: { userIds: ["u1"] },
      },
    });
  });

  it("resolves readable managed agents without losing row expansion", async () => {
    listAgents.mockResolvedValue([
      { result: { items: [{ id: "agent-1", name: "Release assistant" }] } },
    ]);
    useUserSessionsInfinite.mockReturnValue(
      queryResult([
        session({ subjectType: "agent", subjectUrn: "agent:agent-1" }),
      ]),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    const link = await screen.findByRole("link", { name: "Release assistant" });
    expect(link.getAttribute("href")).toBe(
      "/org/projects/project-1/identities/agent%3Aagent-1/overview",
    );
    expect(listAgents).toHaveBeenCalledTimes(1);
    fireEvent.click(
      screen.getByRole("button", { name: "Expand Release assistant" }),
    );
    expect(
      screen.getByRole("button", { name: "Collapse Release assistant" }),
    ).toBeDefined();
  });

  it("no longer offers the client drill-down that filtered the table above", () => {
    // The retired paradigm: clicking a client re-scoped a separate table
    // elsewhere on the page. Grouping replaced it, so the affordance must be
    // gone rather than left pointing at nothing.
    useUserSessionsInfinite.mockReturnValue(queryResult([session({})]));
    useUserSessionClientsInfinite.mockReturnValue(
      queryResult([client({ activeSessionCount: 1 })]),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    expect(screen.queryByText("View sessions")).toBeNull();
  });

  it("refreshes the clients listing after a connection is revoked", () => {
    // The clients table reports a live-session tally that a revoke just
    // decremented; it cannot learn that on its own.
    const refetch = vi.fn();
    useUserSessionsInfinite.mockReturnValue(
      queryResult([session({})], { refetch }),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    // The person's name is a link to their profile; the row opens from
    // anywhere else on it.
    fireEvent.click(screen.getByRole("button", { expanded: false }));
    fireEvent.click(screen.getByText("Revoke connection"));
    fireEvent.click(screen.getByText("Confirm session revoke"));

    expect(invalidateAllUserSessionClients).toHaveBeenCalled();
  });

  it("surfaces a registration with no connections under client grouping", () => {
    // The registrations table used to be the only place an unused client was
    // visible. Folding it into the grouping must not make it disappear —
    // otherwise a registered-but-idle client could never be found or revoked.
    useUserSessionsInfinite.mockReturnValue(queryResult([]));
    useUserSessionClientsInfinite.mockReturnValue(
      queryResult([client({ clientName: "Never Used Client" })]),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    fireEvent.click(screen.getByText("Agent"));

    expect(screen.getByText("Never Used Client")).toBeDefined();

    fireEvent.click(screen.getByText("Never Used Client"));

    expect(
      screen.getByText(/registered but holds no connections/i),
    ).toBeDefined();
  });

  it("offers revoking the registration itself, not just its sessions", () => {
    // Revoking live sessions and revoking the registration are different acts:
    // only the latter stops future connections. Both have to be reachable.
    useUserSessionsInfinite.mockReturnValue(queryResult([session({})]));
    useUserSessionClientsInfinite.mockReturnValue(
      queryResult([client({ clientName: "Test Client" })]),
    );

    renderTab(<ClientsAndSessionsTab issuerId="issuer-1" />);

    fireEvent.click(screen.getByText("Agent"));

    expect(screen.getByText("Revoke registration")).toBeDefined();
    expect(screen.getByText("Revoke all connections")).toBeDefined();
  });
});
