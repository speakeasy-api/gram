import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ShadowMCPInventoryServer } from "@gram/client/models/components/shadowmcpinventoryserver.js";
import { testAccessSummary } from "./shadowMCPInventoryTestFixtures";

const mocks = vi.hoisted(() => ({
  save: vi.fn(),
  startInstall: vi.fn(),
  updateServerConfig: vi.fn(),
  mutateUpdate: vi.fn(),
  fetchQuery: vi.fn(),
  workflowServers: [] as unknown[],
  phase: "configure" as "configure" | "complete",
  statuses: [] as Array<Record<string, unknown>>,
  reset: vi.fn(),
  signInReady: true,
  orgAdmin: true,
  signInUnavailable: false,
  detailsLoading: false,
  detailsError: false,
  details: undefined as
    | { remotes: Array<{ url: string; transportType: string }> }
    | undefined,
}));

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-1", slug: "default" }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({}),
  useProjectSlugForRequests: () => "default",
}));
vi.mock("@/hooks/useMcpServerAuthenticationReadiness", () => ({
  useMcpServerAuthenticationReadiness: () => ({
    ready: mocks.signInReady,
    loading: false,
    unavailable: mocks.signInUnavailable,
  }),
}));
vi.mock("@gram/client/react-query/mcpRegistriesGetServerDetails.js", () => ({
  useMcpRegistriesGetServerDetails: () => ({
    data: mocks.details,
    isLoading: mocks.detailsLoading,
    isError: mocks.detailsError,
  }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string) => scope !== "org:admin" || mocks.orgAdmin,
    isLoading: false,
  }),
}));
vi.mock("@/lib/authorization-servers", () => ({
  useAgentCredentialFields: () => ({ authorizationValue: "" }),
}));
vi.mock("@/pages/catalog/CatalogLogo", () => ({ CatalogLogo: () => null }));
vi.mock(
  "@/pages/mcp/x/tabs/settings/sections/authentication/CreationIdentityChoice",
  () => ({ CreationIdentityChoice: () => <div>identity choice</div> }),
);
vi.mock(
  "@/pages/mcp/x/tabs/settings/sections/authentication/CredentialsSection",
  () => ({ CredentialsSection: () => <div>identity settings</div> }),
);
vi.mock("@gram/client/react-query/getMcpServer.js", () => ({
  useGetMcpServer: () => ({
    data: { id: "server-1", slug: "tracker", visibility: "disabled" },
  }),
  buildGetMcpServerQuery: () => ({ queryKey: ["server-1"] }),
}));
vi.mock("@gram/client/react-query/updateMcpServer.js", () => ({
  useUpdateMcpServerMutation: () => ({ mutateAsync: mocks.mutateUpdate }),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useQueryClient: () => ({ fetchQuery: mocks.fetchQuery }),
}));
vi.mock("@/lib/mcp-server-visibility", () => ({
  invalidateMcpServerQueries: async () => {},
  mcpServerVisibilityUpdateForm: (_server: unknown, visibility: string) => ({
    visibility,
  }),
}));
vi.mock("@/pages/catalog/useRemoteMcpInstallWorkflow", () => ({
  useRemoteMcpInstallWorkflow: ({ servers }: { servers: unknown[] }) => {
    mocks.workflowServers = servers;
    const reset = () => {
      mocks.reset();
      mocks.phase = "configure";
    };
    if (mocks.phase === "complete") {
      return { phase: "complete", statuses: mocks.statuses, reset };
    }
    return {
      phase: "configure",
      serverConfigs: [
        {
          name: "Tracker Cloud",
          identityMode: "user",
          headerValues: {},
        },
      ],
      updateServerConfig: mocks.updateServerConfig,
      setHeaderValue: vi.fn(),
      canInstall: true,
      startInstall: mocks.startInstall,
      reset,
    };
  },
}));
vi.mock("./useSaveShadowMCPOfficialServer", () => ({
  useSaveShadowMCPOfficialServer: () => ({
    save: mocks.save,
    isPending: false,
  }),
}));
vi.mock("@/routes", () => ({
  useRoutes: () => ({
    mcp: {
      details: {
        overview: {
          href: (param: string) => `/acme/projects/default/mcp/${param}`,
        },
        settings: {
          href: (param: string) =>
            `/acme/projects/default/mcp/${param}/settings`,
        },
      },
    },
  }),
}));

import { CatalogOfficialSheet } from "./CatalogOfficialSheet";

const entry = {
  registrySpecifier: "com.example/tracker",
  title: "Tracker Cloud",
  remotes: [
    { url: "https://tracker.example.com/sse", transportType: "sse" },
    {
      url: "https://tracker.example.com/mcp",
      transportType: "streamable-http",
    },
  ],
};

function server(): ShadowMCPInventoryServer {
  return {
    access: "blocked",
    accessSummary: testAccessSummary("blocked"),
    allowedPolicyIds: [],
    blockedPolicyIds: [],
    canonicalServerUrl: "https://tracker.example.com/mcp",
    firstSeen: new Date("2026-01-01T10:00:00Z"),
    lastSeen: new Date("2026-01-02T10:00:00Z"),
    blockedCallCount: 0,
    observedUseCount: 13,
    requestCount: 0,
    serverName: "Tracker",
    serverSlug: "tracker-example-com-mcp-12345678",
    topUsers: [],
    urlHost: "tracker.example.com",
    userCount: 5,
  };
}

function sheet({
  target = entry,
  open = true,
}: { target?: object; open?: boolean } = {}) {
  return (
    <MemoryRouter>
      <CatalogOfficialSheet
        server={server()}
        entry={target as never}
        probe={{
          outcome: "authentication_required",
          protectedResourceMetadataUrl:
            "https://tracker.example.com/.well-known/oauth-protected-resource",
          signInSetup: "manual",
        }}
        open={open}
        onOpenChange={() => {}}
      />
    </MemoryRouter>
  );
}

function renderSheet(target: object = entry) {
  return render(sheet({ target }));
}

/** Starts an install from the sheet, then has it finish with statuses. */
function installWith(statuses: Array<Record<string, unknown>>) {
  const view = renderSheet();
  fireEvent.click(
    screen.getByRole("button", { name: "Add and make official" }),
  );
  mocks.phase = "complete";
  mocks.statuses = statuses;
  view.rerender(sheet());
  return view;
}

describe("CatalogOfficialSheet", () => {
  beforeEach(() => {
    mocks.phase = "configure";
    mocks.statuses = [];
    mocks.save.mockReset();
    mocks.save.mockResolvedValue(undefined);
    mocks.startInstall.mockReset();
    mocks.mutateUpdate.mockReset();
    mocks.fetchQuery.mockReset();
    mocks.reset.mockReset();
    mocks.signInReady = true;
    mocks.orgAdmin = true;
    mocks.signInUnavailable = false;
    mocks.detailsLoading = false;
    mocks.detailsError = false;
    mocks.details = undefined;
  });
  afterEach(cleanup);

  it("uses provider-specific automatic OAuth classification for Airtable", () => {
    renderSheet({
      ...entry,
      registrySpecifier: "com.airtable/mcp",
      supportsDcr: false,
      supportsCimd: false,
    });

    expect(
      screen.getByText("Each person signs in as themselves."),
    ).toBeTruthy();
    expect(screen.queryByText(/client you register/)).toBeNull();
  });

  it("installs only the endpoint people use, then links it", async () => {
    const view = renderSheet();
    expect(screen.getByText("Add from the catalog")).toBeTruthy();
    expect(
      (mocks.workflowServers[0] as { remotes: Array<{ url: string }> }).remotes,
    ).toEqual([
      {
        url: "https://tracker.example.com/mcp",
        transportType: "streamable-http",
      },
    ]);

    fireEvent.click(
      screen.getByRole("button", { name: "Add and make official" }),
    );
    expect(mocks.startInstall).toHaveBeenCalled();

    mocks.phase = "complete";
    mocks.statuses = [
      {
        status: "completed",
        name: "Tracker Cloud",
        mcpServerId: "server-1",
        mcpServerParam: "tracker",
      },
    ];
    view.rerender(
      <MemoryRouter>
        <CatalogOfficialSheet
          server={server()}
          entry={entry as never}
          probe={null}
          open
          onOpenChange={() => {}}
        />
      </MemoryRouter>,
    );

    expect(await screen.findByText("Official server set")).toBeTruthy();
    expect(mocks.save).toHaveBeenCalledWith({
      serverUrl: "https://tracker.example.com/mcp",
      mcpServerId: "server-1",
    });
  });

  it("sets up sign-in in the sheet, then turns the server on and links it", async () => {
    mocks.fetchQuery.mockResolvedValue({
      id: "server-1",
      slug: "tracker",
      visibility: "disabled",
    });
    mocks.mutateUpdate.mockResolvedValue({
      id: "server-1",
      slug: "tracker",
      name: "Tracker Cloud",
      visibility: "private",
    });
    installWith([
      {
        status: "failed",
        name: "Tracker Cloud",
        mcpServerId: "server-1",
        mcpServerParam: "tracker",
        setupRequired: "Automatic client registration is unavailable.",
      },
    ]);

    expect(await screen.findByText("Set up sign-in")).toBeTruthy();
    expect(screen.getByText("identity settings")).toBeTruthy();
    expect(mocks.save).not.toHaveBeenCalled();

    fireEvent.click(
      screen.getByRole("button", { name: "Turn on and make official" }),
    );
    expect(await screen.findByText("Official server set")).toBeTruthy();
    expect(mocks.mutateUpdate).toHaveBeenCalledWith({
      request: { updateMcpServerForm: { visibility: "private" } },
    });
    expect(mocks.save).toHaveBeenCalledWith({
      serverUrl: "https://tracker.example.com/mcp",
      mcpServerId: "server-1",
    });
  });

  it("starts over with the form editable when nothing could be added", async () => {
    installWith([
      { status: "failed", name: "Tracker Cloud", error: "Upstream refused." },
    ]);

    expect(await screen.findByText("Upstream refused.")).toBeTruthy();
    expect(mocks.reset).toHaveBeenCalled();
    const add = screen.getByRole("button", { name: "Add and make official" });
    expect((add as HTMLButtonElement).disabled).toBe(false);
  });

  it("says the server is added but not linked when the link fails", async () => {
    mocks.save.mockRejectedValue(new Error("nope"));
    installWith([
      {
        status: "completed",
        name: "Tracker Cloud",
        mcpServerId: "server-1",
        mcpServerParam: "tracker",
      },
    ]);

    expect(await screen.findByText("Server added")).toBeTruthy();
    expect(screen.queryByText("Official server set")).toBeNull();
    expect(
      screen.getByText("Added, but not yet the official version of Tracker."),
    ).toBeTruthy();
  });

  it("keeps Turn on off until a credential is set up, and shows why setup is needed", async () => {
    mocks.signInReady = false;
    installWith([
      {
        status: "failed",
        name: "Tracker Cloud",
        mcpServerId: "server-1",
        mcpServerParam: "tracker",
        setupRequired: "Automatic client registration is unavailable.",
      },
    ]);

    expect(
      await screen.findByText("Automatic client registration is unavailable."),
    ).toBeTruthy();
    const turnOn = screen.getByRole("button", {
      name: "Turn on and make official",
    });
    expect((turnOn as HTMLButtonElement).disabled).toBe(true);
    expect(
      screen.getByText(
        "Add or turn on a credential above to enable this server.",
      ),
    ).toBeTruthy();
  });

  it("hands off incomplete setup to an admin without prompting project writers to add credentials", async () => {
    mocks.orgAdmin = false;
    mocks.signInReady = false;
    installWith([
      {
        status: "failed",
        name: "Tracker Cloud",
        mcpServerId: "server-1",
        mcpServerParam: "tracker",
        setupRequired: "Automatic client registration is unavailable.",
      },
    ]);

    expect(
      await screen.findByText(/Ask an organization admin to open this server/),
    ).toBeTruthy();
    expect(screen.queryByText(/Add or turn on a credential above/)).toBeNull();
    const turnOn = screen.getByRole("button", {
      name: "Turn on and make official",
    });
    expect((turnOn as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows why turning the server on failed", async () => {
    mocks.fetchQuery.mockResolvedValue({
      id: "server-1",
      slug: "tracker",
      visibility: "disabled",
    });
    mocks.mutateUpdate.mockRejectedValue(new Error("Could not enable it."));
    installWith([
      {
        status: "failed",
        name: "Tracker Cloud",
        mcpServerId: "server-1",
        mcpServerParam: "tracker",
        setupRequired: "Automatic client registration is unavailable.",
      },
    ]);

    fireEvent.click(
      await screen.findByRole("button", { name: "Turn on and make official" }),
    );
    expect(await screen.findByText("Could not enable it.")).toBeTruthy();
    expect(mocks.save).not.toHaveBeenCalled();
  });

  it("installs from the entry's details, not the listing", () => {
    mocks.details = {
      remotes: [
        {
          url: "https://tracker.example.com/mcp",
          transportType: "streamable-http",
          headers: [{ name: "X-Api-Key", isRequired: true }],
        } as never,
      ],
    };
    renderSheet({ ...entry, registryId: "registry-1", remotes: undefined });

    expect(
      (mocks.workflowServers[0] as { remotes: Array<{ url: string }> }).remotes,
    ).toEqual(mocks.details.remotes);
  });

  it("does not add an endpoint the catalog lists only over SSE", () => {
    renderSheet({
      ...entry,
      remotes: [
        { url: "https://tracker.example.com/mcp", transportType: "sse" },
      ],
    });

    expect(mocks.workflowServers).toEqual([]);
    expect(
      screen.getByText(/only over a connection Speakeasy cannot add/),
    ).toBeTruthy();
    const add = screen.getByRole("button", { name: "Add and make official" });
    expect((add as HTMLButtonElement).disabled).toBe(true);
  });

  it("does not replay a finished install when the sheet opens again", async () => {
    const view = installWith([
      {
        status: "completed",
        name: "Tracker Cloud",
        mcpServerId: "server-1",
        mcpServerParam: "tracker",
      },
    ]);
    expect(await screen.findByText("Official server set")).toBeTruthy();
    expect(mocks.save).toHaveBeenCalledTimes(1);

    // The workflow keeps its complete phase while the sheet is closed.
    view.rerender(sheet({ open: false }));
    view.rerender(sheet());

    expect(await screen.findByText("Add from the catalog")).toBeTruthy();
    expect(mocks.save).toHaveBeenCalledTimes(1);
  });

  it("shows an unavailable check without blocking turn on", async () => {
    mocks.signInReady = false;
    mocks.signInUnavailable = true;
    installWith([
      {
        status: "failed",
        name: "Tracker Cloud",
        mcpServerId: "server-1",
        mcpServerParam: "tracker",
        setupRequired: "Automatic client registration is unavailable.",
      },
    ]);

    const turnOn = await screen.findByRole("button", {
      name: "Turn on and make official",
    });
    expect((turnOn as HTMLButtonElement).disabled).toBe(false);
    expect(
      screen.getByText(
        "Could not verify sign-in to the resource behind this server.",
      ),
    ).toBeTruthy();
  });

  it("keeps Add and make official off while the catalog entry loads", () => {
    mocks.detailsLoading = true;
    renderSheet({ ...entry, registryId: "registry-1", remotes: undefined });

    expect(screen.getByText("Loading the catalog entry")).toBeTruthy();
    const add = screen.getByRole("button", { name: "Add and make official" });
    expect((add as HTMLButtonElement).disabled).toBe(true);
  });

  it("keeps Add and make official off when the catalog entry cannot be loaded", () => {
    mocks.detailsError = true;
    renderSheet({ ...entry, registryId: "registry-1", remotes: undefined });

    expect(
      screen.getByText(/The catalog entry could not be loaded/),
    ).toBeTruthy();
    const add = screen.getByRole("button", { name: "Add and make official" });
    expect((add as HTMLButtonElement).disabled).toBe(true);
  });
});
