import { waitForHookState as waitFor } from "@/test/waitForHookState";
import { accountSetupUrls } from "@/pages/catalog/account-provider";
import { snowflakeSetupUrl } from "@/pages/catalog/snowflake-install";
import {
  loadProviderProgress,
  providerSourceFingerprint,
  saveProviderProgress,
} from "./provider-setup";
import { queryKeyRemoteSessionClient } from "@gram/client/react-query/remoteSessionClient";
import { queryKeyMcpServerAuthentication } from "@gram/client/react-query/mcpServerAuthentication";
import { useReducer, type PropsWithChildren } from "react";
import { act, cleanup, renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { GramError } from "@gram/client/models/errors/gramerror";
import type { McpServer } from "@gram/client/models/components/mcpserver";
import {
  initialState,
  reduce,
  type State,
} from "@/pages/catalog/provider-setup/state";
import {
  latticeScopes,
  scopesFor,
} from "@/pages/catalog/provider-setup/provider-data";
import { BIGQUERY_SCOPE } from "@/pages/catalog/provider-setup/bigquery";
import { COMPUTE_ENGINE_SCOPE } from "@/pages/catalog/provider-setup/compute-engine";
import { useProviderConnection } from "./useProviderConnection";

const mocks = vi.hoisted(() => ({
  associations: vi.fn(),
  authentication: vi.fn(),
  client: vi.fn(),
  sessions: vi.fn(),
  commit: vi.fn(),
  provider: vi.fn(),
  fetchProviderMetadata: vi.fn(),
  discoverProtectedResource: vi.fn(),
  issuer: vi.fn(),
  createIssuer: vi.fn(),
  server: vi.fn(),
  updateServer: vi.fn(),
  updateClient: vi.fn(),
  revoke: vi.fn(),
  probe: vi.fn(),
  remote: vi.fn(),
  updateRemote: vi.fn(),
  headers: vi.fn(),
  createHeader: vi.fn(),
  updateHeader: vi.fn(),
  deleteHeader: vi.fn(),
  linkedServers: vi.fn(),
  serverUrl: "https://platform.example",
}));
vi.mock("@/contexts/Sdk", () => {
  const client = {
    remoteSessions: {
      listServerClientAssociations: mocks.associations,
      list: mocks.sessions,
      commitServerIdentityConfiguration: mocks.commit,
      revoke: mocks.revoke,
    },
    authClients: {
      getMcpServerAuthentication: mocks.authentication,
    },
    remoteSessionClients: {
      get: mocks.client,
      update: async (request: {
        updateRemoteSessionClientForm: { id: string; scope: string[] };
      }) => {
        const result = await mocks.updateClient(request);
        const current = await mocks.client({
          id: request.updateRemoteSessionClientForm.id,
        });
        mocks.client.mockResolvedValue({
          ...current,
          scope: request.updateRemoteSessionClientForm.scope,
        });
        return result;
      },
    },
    remoteSessionIssuers: {
      get: mocks.provider,
      fetchMetadata: mocks.fetchProviderMetadata,
    },
    userSessionIssuers: { get: mocks.issuer, create: mocks.createIssuer },
    mcpServers: {
      get: mocks.server,
      update: mocks.updateServer,
      list: mocks.linkedServers,
    },
    remoteMcp: {
      getServer: mocks.remote,
      updateServer: mocks.updateRemote,
      discoverProtectedResourceMetadata: mocks.discoverProtectedResource,
      listServerHeaders: mocks.headers,
      createServerHeader: mocks.createHeader,
      updateServerHeader: mocks.updateHeader,
      deleteServerHeader: mocks.deleteHeader,
    },
  };
  return { useSdkClient: () => client };
});
vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({ user: { id: "person" }, session: "dashboard-session" }),
  useProject: () => ({ id: "project", slug: "example-project" }),
}));
vi.mock("@gram/client/funcs/remoteSessionsTestServerConnection", () => ({
  remoteSessionsTestServerConnection: mocks.probe,
}));
vi.mock("@/lib/utils", () => ({
  getServerURL: () => mocks.serverUrl,
  mcpConnectionUrl: (url: string) => url,
  firstPartyConnectUrl: (url: string) => `${url}/connect/first-party`,
}));
vi.mock("@/lib/route-errors", () => ({
  isNotFoundError: (err: { statusCode?: number }) => err.statusCode === 404,
}));

const server = {
  id: "server-123456789012",
  visibility: "private",
  userSessionIssuerId: "project-issuer",
  platformEndpointSlug: "demo-endpoint",
  remoteMcpServerId: "upstream",
  environmentId: "env",
  toolVariationsGroupId: "variations",
} as McpServer;
const clients: QueryClient[] = [];
function mount(
  provider: State["provider"],
  override: Partial<State> = {},
  source = {
    url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
    instanceUrl: "",
  },
  onConfigured?: () => Promise<void>,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  clients.push(client);
  type HookProps = { mcpServer: McpServer; currentSource?: typeof source };
  const initialProps: HookProps = { mcpServer: server };
  return renderHook(
    ({ mcpServer, currentSource = source }: HookProps) => {
      const [state, dispatch] = useReducer(reduce, {
        ...initialState(provider),
        ...override,
        ...(provider === "salesforce"
          ? {
              values: {
                ...initialState(provider).values,
                ...override.values,
                clientSecret: override.values?.clientSecret || "secret",
              },
            }
          : {}),
      });
      const connection = useProviderConnection(
        state,
        dispatch,
        mcpServer,
        provider === "salesforce" ||
          provider === "snowflake" ||
          provider === "okta" ||
          provider === "bamboohr" ||
          provider === "netsuite" ||
          provider === "pendo" ||
          provider === "pigment"
          ? currentSource
          : undefined,
        onConfigured,
      );
      return { state, ...connection };
    },
    {
      initialProps,
      wrapper: ({ children }: PropsWithChildren) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    },
  );
}
function saved(
  provider: "slack" | "github" | "bigquery",
  scopes: string[] = [],
) {
  mocks.associations.mockResolvedValue({
    associations: [
      {
        issuerUrl:
          provider === "github"
            ? "https://github.com/login/oauth"
            : provider === "bigquery"
              ? "https://accounts.google.com"
              : "https://mcp.slack.com",
        remoteSessionClientId: "client",
        serverCount: 1,
      },
    ],
  });
  mocks.client.mockResolvedValue({
    id: "client",
    scope: scopes,
    callbackUrl: "https://platform.example/callback",
    tokenEndpointAuthMethod:
      provider === "bigquery" ? "client_secret_post" : undefined,
  });
}
async function* pages(items: unknown[]) {
  yield { result: { items } };
}
beforeEach(() => {
  vi.resetAllMocks();
  mocks.serverUrl = "https://platform.example";
  mocks.remote.mockResolvedValue({
    id: "upstream",
    url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
  });
  mocks.headers.mockResolvedValue({ headers: [] });
  mocks.linkedServers.mockResolvedValue({ mcpServers: [server] });
  mocks.updateRemote.mockImplementation(async ({ updateServerForm }) => {
    const value = { id: "upstream", ...updateServerForm };
    mocks.remote.mockResolvedValue(value);
    return value;
  });
  mocks.associations.mockResolvedValue({ associations: [] });
  mocks.authentication.mockResolvedValue({ clients: [] });
  mocks.sessions.mockImplementation(async () => pages([]));
  mocks.server.mockResolvedValue(server);
  mocks.issuer.mockResolvedValue({
    id: "project-issuer",
    projectId: "project",
  });
  mocks.provider.mockResolvedValue({ id: "provider" });
  mocks.commit.mockResolvedValue({ status: "registered" });
  mocks.updateServer.mockImplementation(async ({ updateMcpServerForm }) => {
    const updated = { ...server, ...updateMcpServerForm };
    mocks.server.mockResolvedValue(updated);
    return updated;
  });
  mocks.probe.mockResolvedValue({
    ok: true,
    value: {
      status: "ready",
      code: "ready",
      message: "Connected.",
      toolCount: 2,
    },
  });
  vi.spyOn(window, "open").mockReturnValue(null);
});
afterEach(() => {
  cleanup();
  clients.splice(0).forEach((c) => c.clear());
  vi.restoreAllMocks();
});

describe("live provider setup", () => {
  it.each(["slack", "github"] as const)(
    "saves %s credentials through the backend and clears the form",
    async (provider) => {
      const state = initialState(provider);
      const { result } = mount(provider, {
        step: "credentials",
        values: {
          ...state.values,
          clientId: " app-id ",
          clientSecret: " app-secret ",
        },
      });
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.state.saved).toBe(true));
      expect(mocks.commit).toHaveBeenCalledWith({
        commitServerIdentityConfigurationForm: expect.objectContaining({
          mcpServerId: server.id,
          targetServerOnly: true,
          providerId: "provider",
          clientMode: "manual",
          clientConfiguration: {
            clientId: "app-id",
            clientSecret: "app-secret",
            tokenEndpointAuthMethod: "client_secret_post",
            scope: provider === "slack" ? scopesFor(state) : [],
          },
        }),
      });
      expect(result.current.state.values.clientId).toBe("");
      expect(result.current.state.values.clientSecret).toBe("");
      expect(result.current.state.step).toBe("test");
      expect(result.current.state.authorized).toBe(false);
    },
  );

  it("saves Google OAuth credentials with the exact issuer, endpoints, and BigQuery scope", async () => {
    mocks.provider.mockRejectedValue({ statusCode: 404 });
    const state = initialState("bigquery");
    const { result } = mount("bigquery", {
      step: "credentials",
      values: {
        ...state.values,
        clientId: " google-client ",
        clientSecret: " google-secret ",
      },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(mocks.commit).toHaveBeenCalledWith({
      commitServerIdentityConfigurationForm: expect.objectContaining({
        mcpServerId: server.id,
        targetServerOnly: true,
        createProvider: expect.objectContaining({
          name: "Google",
          issuer: "https://accounts.google.com",
          authorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth",
          tokenEndpoint: "https://oauth2.googleapis.com/token",
          authorizationResponseIssParameterSupported: true,
          tokenEndpointAuthMethodsSupported: ["client_secret_post"],
        }),
        clientMode: "manual",
        clientConfiguration: {
          clientId: "google-client",
          clientSecret: "google-secret",
          tokenEndpointAuthMethod: "client_secret_post",
          scope: [BIGQUERY_SCOPE],
        },
      }),
    });
    expect(result.current.state.step).toBe("test");
  });

  it.each([undefined, "none"])(
    "asks for BigQuery credentials again when the token auth method is %s",
    async (tokenEndpointAuthMethod) => {
      saved("bigquery", [BIGQUERY_SCOPE]);
      mocks.client.mockResolvedValue({
        id: "client",
        scope: [BIGQUERY_SCOPE],
        tokenEndpointAuthMethod,
        callbackUrl: "https://platform.example/callback",
      });
      const { result } = mount("bigquery", { step: "test" });
      await waitFor(() => expect(result.current.loading).toBe(false));
      // The saved-client check dispatches configChanged one render after loading settles.
      await waitFor(() =>
        expect(result.current.state.configChanged).toBe(true),
      );
      expect(result.current.state.saved).toBe(false);
    },
  );

  it("signs in and verifies Google BigQuery through the shared connection flow", async () => {
    saved("bigquery", [BIGQUERY_SCOPE]);
    const popup = {
      closed: true,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("bigquery", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));

    act(() => result.current.signIn());
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(result.current.state.authorized).toBe(true));
    expect(result.current.state.tested).toBe(false);

    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.state.tested).toBe(true));
    expect(result.current.toolCount).toBe(2);
    expect(mocks.probe).toHaveBeenCalled();
  });

  it.each([
    ["bigquery", BIGQUERY_SCOPE],
    ["compute-engine", COMPUTE_ENGINE_SCOPE],
  ] as const)(
    "reuses the shared Google issuer for %s while saving its own scope",
    async (provider, scope) => {
      mocks.provider.mockResolvedValue({
        id: "google-provider",
        name: "Google",
      });
      const state = initialState(provider);
      const { result } = mount(provider, {
        step: "credentials",
        values: {
          ...state.values,
          clientId: `${provider}-client`,
          clientSecret: `${provider}-secret`,
        },
      });
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.state.saved).toBe(true));

      expect(mocks.provider).toHaveBeenCalledWith({
        issuer: "https://accounts.google.com",
      });
      expect(mocks.commit).toHaveBeenCalledWith({
        commitServerIdentityConfigurationForm: expect.objectContaining({
          mcpServerId: server.id,
          providerId: "google-provider",
          createProvider: undefined,
          clientConfiguration: expect.objectContaining({
            scope: [scope],
          }),
        }),
      });
    },
  );

  it("isolates an organization issuer and preserves the server references before binding the app", async () => {
    mocks.issuer.mockImplementation(async ({ slug }) => {
      if (slug) throw { statusCode: 404 };
      return { id: "organization-issuer" };
    });
    mocks.createIssuer.mockResolvedValue({ id: "demo-issuer" });
    mocks.provider.mockRejectedValue({ statusCode: 404 });
    const state = initialState("slack");
    const { result } = mount("slack", {
      step: "credentials",
      values: {
        ...state.values,
        clientId: "app-id",
        clientSecret: "app-secret",
      },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.pending).toBeNull());
    expect(mocks.updateServer).toHaveBeenCalledWith({
      updateMcpServerForm: {
        id: server.id,
        visibility: "private",
        remoteMcpServerId: "upstream",
        environmentId: "env",
        toolVariationsGroupId: "variations",
        userSessionIssuerId: "demo-issuer",
      },
    });
    expect(mocks.commit).toHaveBeenCalledWith({
      commitServerIdentityConfigurationForm: expect.objectContaining({
        createProvider: expect.objectContaining({
          issuer: "https://mcp.slack.com",
          authorizationEndpoint: "https://slack.com/oauth/v2_user/authorize",
          tokenEndpoint: "https://slack.com/api/oauth.v2.user.access",
          authorizationResponseIssParameterSupported: false,
        }),
      }),
    });
    expect(mocks.updateServer.mock.invocationCallOrder[0]).toBeLessThan(
      mocks.commit.mock.invocationCallOrder[0]!,
    );
  });

  it("keeps a rejected save on the credentials step without marking it saved", async () => {
    mocks.commit.mockRejectedValue(new Error("Saving failed"));
    const state = initialState("slack");
    const { result } = mount("slack", {
      step: "credentials",
      values: { ...state.values, clientId: "id", clientSecret: "secret" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(result.current.errorStep).toBe("save");
    expect(result.current.state.saved).toBe(false);
    expect(result.current.state.step).toBe("credentials");
    expect(result.current.state.values.clientSecret).toBe("secret");
    mocks.commit.mockResolvedValue({ status: "registered" });
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.error).toBeNull();
    expect(result.current.state.values.clientSecret).toBe("");
  });

  it("requires a dedicated identity when the backend refuses a shared save", async () => {
    mocks.commit.mockRejectedValue(
      new GramError("internal detail", {
        request: new Request("https://platform.example"),
        response: new Response("", { status: 409 }),
        body: "",
      }),
    );
    const state = initialState("slack");
    const { result } = mount("slack", {
      step: "credentials",
      values: { ...state.values, clientId: "id", clientSecret: "secret" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("settings"));
    expect(result.current.state.saved).toBe(false);
    expect(result.current.error).not.toContain("internal detail");
  });

  it("can retry a failed saved-configuration lookup", async () => {
    mocks.associations.mockRejectedValueOnce(new Error("Unavailable"));
    const { result } = mount("slack");
    await waitFor(() => expect(result.current.error).toContain("load saved"));
    expect(result.current.loading).toBe(true);
    act(() => result.current.retryLoad());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBeNull();
  });

  it("marks sign-in successful only after the backend verifies the connection", async () => {
    saved("slack", scopesFor(initialState("slack")));
    vi.mocked(window.open).mockReturnValue({
      closed: true,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    } as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(result.current.state.authorized).toBe(true));
    expect(result.current.state.tested).toBe(false);
    expect(result.current.error).toBeNull();
    expect(mocks.probe).toHaveBeenCalled();
  });

  it("opens Slack sign-in on this server's first-party endpoint with the saved scopes", async () => {
    saved("slack", scopesFor(initialState("slack")));
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", {
      step: "test",
    });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.callbackUrl).toBe(
      "https://platform.example/callback",
    );
    act(() => result.current.signIn());
    await waitFor(() =>
      expect(popup.location.href).toBe(
        "https://platform.example/mcp/demo-endpoint/connect/first-party",
      ),
    );
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(result.current.state.authorized).toBe(true));
    expect(mocks.updateClient).not.toHaveBeenCalled();
  });

  it("does not infer sign-in from returning to or closing the provider tab", async () => {
    saved("slack");
    mocks.probe.mockResolvedValue({
      ok: true,
      value: {
        status: "authorization_required",
        code: "authorization_required",
        message: "Sign in first.",
      },
    });
    const popup = {
      closed: true,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() =>
      expect(result.current.error).toContain("did not finish"),
    );
    expect(result.current.state.authorized).toBe(false);
    expect(result.current.state.tested).toBe(false);
  });

  it("lets the user cancel waiting for sign-in", async () => {
    saved("slack");
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    expect(result.current.pending).toBe("signin");
    act(() => result.current.cancelSignIn());
    await waitFor(() => expect(result.current.pending).toBeNull());
    expect(popup.close).toHaveBeenCalled();
    expect(result.current.state.authorized).toBe(false);
    expect(result.current.state.tested).toBe(false);
  });

  it("refuses a write grant returned for a read-only configuration", async () => {
    const state = initialState("slack");
    state.values.access = "read";
    saved("slack", scopesFor(state));
    mocks.sessions
      .mockImplementationOnce(async () => pages([]))
      .mockImplementation(async () =>
        pages([
          {
            id: "broader-grant",
            userSessionIssuerId: "project-issuer",
            scopes: ["channels:read", "chat:write"],
          },
        ]),
      );
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    await waitFor(() => expect(result.current.recovery).toBe("permissions"));
    expect(result.current.error).toContain("still granting write access");
    expect(mocks.revoke).toHaveBeenCalledWith({ id: "broader-grant" });
    expect(result.current.state.authorized).toBe(false);
    expect(result.current.state.tested).toBe(false);
  });
  it("does not revoke grants from a cancelled read-only sign-in check", async () => {
    const state = initialState("slack");
    state.values.access = "read";
    saved("slack", scopesFor(state));
    let finish!: (
      value: AsyncGenerator<{ result: { items: unknown[] } }>,
    ) => void;
    mocks.sessions
      .mockImplementationOnce(async () => pages([]))
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            finish = resolve;
          }),
      );
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    await waitFor(() => expect(mocks.sessions).toHaveBeenCalledTimes(2));
    act(() => result.current.cancelSignIn());
    await act(async () =>
      finish(
        pages([
          {
            id: "new-grant",
            userSessionIssuerId: "project-issuer",
            scopes: ["chat:write"],
          },
        ]),
      ),
    );
    expect(mocks.revoke).not.toHaveBeenCalled();
    expect(result.current.state.authorized).toBe(false);
    expect(result.current.pending).toBeNull();
  });

  it("refuses a non-local HTTP sign-in URL before opening a popup", async () => {
    mocks.serverUrl = "http://platform.example";
    saved("slack", scopesFor(initialState("slack")));
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    expect(result.current.error).toContain("HTTPS");
    expect(window.open).not.toHaveBeenCalled();
  });
  it("allows HTTP only for the local development sign-in endpoint", async () => {
    mocks.serverUrl = "http://localhost:1234";
    saved("slack", scopesFor(initialState("slack")));
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    await waitFor(() =>
      expect(popup.location.href).toBe(
        "http://localhost:1234/mcp/demo-endpoint/connect/first-party",
      ),
    );
  });
  it("loads canonically equivalent Slack issuer URLs", async () => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "HTTPS://MCP.SLACK.COM:443/",
          remoteSessionClientId: "client",
          serverCount: 1,
        },
      ],
    });
    const { result } = mount("slack");
    await waitFor(() => expect(result.current.state.saved).toBe(true));
  });
  it("does not enable a disabled server before credential saving succeeds", async () => {
    const disabled = {
      ...server,
      visibility: "disabled",
      userSessionIssuerId: "organization-issuer",
    };
    mocks.server.mockResolvedValue(disabled);
    mocks.issuer.mockImplementation(async ({ slug }) => {
      if (slug) throw { statusCode: 404 };
      return { id: "organization-issuer" };
    });
    mocks.createIssuer.mockResolvedValue({ id: "isolated" });
    mocks.commit.mockRejectedValue(new Error("Rejected"));
    const initial = initialState("slack");
    const { result } = mount("slack", {
      step: "credentials",
      values: { ...initial.values, clientId: "id", clientSecret: "secret" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(mocks.updateServer).toHaveBeenCalledExactlyOnceWith({
      updateMcpServerForm: expect.objectContaining({
        visibility: "disabled",
        userSessionIssuerId: "isolated",
      }),
    });
    expect(result.current.state.saved).toBe(false);
  });

  it("saves replacement credentials after retrying a failed permissions update", async () => {
    saved("slack", scopesFor(initialState("slack")));
    const { result } = mount("slack", { step: "credentials" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.dispatch({ type: "connection", saved: false }));
    mocks.updateClient.mockRejectedValueOnce(new Error("Offline"));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(result.current.error).toBeTruthy());
    act(() =>
      result.current.changeField({
        field: "clientId",
        value: "replacement-id",
      }),
    );
    act(() =>
      result.current.changeField({
        field: "clientSecret",
        value: "replacement-secret",
      }),
    );
    act(() => result.current.next());
    await waitFor(() => expect(mocks.commit).toHaveBeenCalled());
    expect(mocks.commit).toHaveBeenCalledWith(
      expect.objectContaining({
        commitServerIdentityConfigurationForm: expect.objectContaining({
          clientConfiguration: expect.objectContaining({
            clientId: "replacement-id",
            clientSecret: "replacement-secret",
          }),
        }),
      }),
    );
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.state.step).toBe("test");
  });
  it("cancels a stale credential save when the rendered identity changes", async () => {
    let finish!: (value: { id: string }) => void;
    mocks.provider.mockImplementation(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    );
    const state = initialState("slack");
    const hook = mount("slack", {
      step: "credentials",
      values: { ...state.values, clientId: "id", clientSecret: "secret" },
    });
    await waitFor(() => expect(hook.result.current.loading).toBe(false));
    act(() => hook.result.current.next());
    await waitFor(() => expect(mocks.provider).toHaveBeenCalled());
    hook.rerender({
      mcpServer: { ...server, userSessionIssuerId: "replacement-issuer" },
    });
    await act(async () => finish({ id: "provider" }));
    await waitFor(() => expect(hook.result.current.pending).toBeNull());
    expect(mocks.commit).not.toHaveBeenCalled();
    expect(hook.result.current.state.saved).toBe(false);
    expect(hook.result.current.state.step).toBe("credentials");
  });
  it("detects identity changes made by another editor before committing", async () => {
    mocks.server.mockResolvedValueOnce(server).mockResolvedValue({
      ...server,
      userSessionIssuerId: "replacement-issuer",
    });
    const state = initialState("slack");
    const { result } = mount("slack", {
      step: "credentials",
      values: { ...state.values, clientId: "id", clientSecret: "secret" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("settings"));
    expect(mocks.commit).not.toHaveBeenCalled();
    expect(result.current.state.saved).toBe(false);
  });

  it("revokes every user's grant on this issuer when permissions change", async () => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.sessions.mockImplementation(async () =>
      pages([
        { id: "current-user", userSessionIssuerId: "project-issuer" },
        { id: "other-user", userSessionIssuerId: "project-issuer" },
        { id: "other-issuer", userSessionIssuerId: "another-issuer" },
      ]),
    );
    const { result } = mount("slack", { step: "app" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(mocks.updateClient).toHaveBeenCalled());
    expect(mocks.sessions).toHaveBeenCalledWith({
      remoteSessionClientId: "client",
    });
    expect(mocks.revoke.mock.calls).toEqual([
      [{ id: "current-user" }],
      [{ id: "other-user" }],
    ]);
  });
  it("invalidates the stored grant even while replacement credentials are being edited", async () => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.sessions.mockImplementation(async () =>
      pages([{ id: "old-grant", userSessionIssuerId: "project-issuer" }]),
    );
    const { result } = mount("slack", { step: "app" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.dispatch({
        type: "connection",
        saved: false,
        authorized: false,
        tested: false,
      }),
    );
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() =>
      expect(mocks.revoke).toHaveBeenCalledWith({ id: "old-grant" }),
    );
    expect(result.current.state.saved).toBe(false);
  });
  it("rechecks whether the app became shared before changing its permissions", async () => {
    saved("slack", scopesFor(initialState("slack")));
    const { result } = mount("slack", { step: "app" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://mcp.slack.com",
          remoteSessionClientId: "client",
          serverCount: 2,
        },
      ],
    });
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(result.current.recovery).toBe("settings"));
    expect(mocks.revoke).not.toHaveBeenCalled();
    expect(mocks.updateClient).not.toHaveBeenCalled();
  });
  it("clears successful verification when the server identity changes", async () => {
    saved("slack", scopesFor(initialState("slack")));
    const hook = mount("slack", { step: "test" });
    await waitFor(() => expect(hook.result.current.state.saved).toBe(true));
    act(() => hook.result.current.testConnection());
    await waitFor(() => expect(hook.result.current.state.tested).toBe(true));
    mocks.associations.mockResolvedValue({ associations: [] });
    hook.rerender({
      mcpServer: { ...server, userSessionIssuerId: "replacement-issuer" },
    });
    await waitFor(() => expect(hook.result.current.loading).toBe(false));
    expect(hook.result.current.state.saved).toBe(false);
    expect(hook.result.current.state.authorized).toBe(false);
    expect(hook.result.current.state.tested).toBe(false);
    expect(hook.result.current.toolCount).toBeNull();
  });

  it("invalidates the old Slack grant as soon as permissions change, before updating scopes", async () => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.sessions.mockImplementation(async () =>
      pages([
        { id: "own-grant", userSessionIssuerId: "project-issuer" },
        { id: "other-issuer", userSessionIssuerId: "elsewhere" },
      ]),
    );
    const { result } = mount("slack", {
      step: "app",
      authorized: true,
      tested: true,
    });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(mocks.updateClient).toHaveBeenCalled());
    expect(mocks.revoke).toHaveBeenCalledExactlyOnceWith({ id: "own-grant" });
    expect(mocks.revoke.mock.invocationCallOrder[0]).toBeLessThan(
      mocks.updateClient.mock.invocationCallOrder[0]!,
    );
    expect(result.current.state.authorized).toBe(false);
    expect(result.current.state.tested).toBe(false);
  });

  it("cannot verify an old grant while a Slack permission update is in flight", async () => {
    saved("slack", scopesFor(initialState("slack")));
    let finish!: () => void;
    mocks.updateClient.mockImplementation(
      () =>
        new Promise<void>((resolve) => {
          finish = resolve;
        }),
    );
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(mocks.updateClient).toHaveBeenCalled());
    act(() => result.current.signIn());
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    expect(mocks.probe).not.toHaveBeenCalled();
    expect(result.current.state.authorized).toBe(false);
    await act(async () => finish());
    act(() => result.current.signIn());
    await waitFor(() =>
      expect(popup.location.href).toContain("/connect/first-party"),
    );
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(result.current.state.authorized).toBe(true));
    expect(mocks.updateClient).toHaveBeenCalledTimes(1);
  });

  it("waits for permission repair before verifying a retried Slack sign-in", async () => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.updateClient.mockRejectedValueOnce(new Error("Unavailable"));
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(result.current.error).toContain("permissions"));
    let finish!: () => void;
    mocks.updateClient.mockImplementation(
      () =>
        new Promise<void>((resolve) => {
          finish = resolve;
        }),
    );
    act(() => result.current.signIn());
    await waitFor(() => expect(mocks.updateClient).toHaveBeenCalledTimes(2));
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    expect(result.current.pending).toBe("signin");
    expect(popup.location.href).toBe("");
    expect(mocks.probe).not.toHaveBeenCalled();
    await act(async () => finish());
    await waitFor(() => expect(result.current.state.authorized).toBe(true));
    expect(result.current.state.tested).toBe(false);
  });

  it("keeps permission repair locked after cancelling sign-in until the mutation settles", async () => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.updateClient.mockRejectedValueOnce(new Error("Unavailable"));
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(result.current.error).toContain("permissions"));
    let finish!: () => void;
    mocks.updateClient.mockImplementation(
      () =>
        new Promise<void>((resolve) => {
          finish = resolve;
        }),
    );
    act(() => result.current.signIn());
    await waitFor(() => expect(mocks.updateClient).toHaveBeenCalledTimes(2));
    act(() => result.current.cancelSignIn());
    expect(result.current.pending).toBe("save");
    act(() => result.current.changeField({ field: "access", value: "all" }));
    expect(result.current.state.values.access).toBe("read");
    await act(async () => finish());
    await waitFor(() => expect(result.current.pending).toBeNull());
    expect(popup.location.href).toBe("");
    expect(result.current.state.authorized).toBe(false);
    expect(mocks.probe).not.toHaveBeenCalled();
  });

  it("blocks progression after failed Slack grant invalidation and retries on Continue", async () => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.sessions.mockImplementation(async () =>
      pages([{ id: "own-grant", userSessionIssuerId: "project-issuer" }]),
    );
    mocks.revoke.mockRejectedValueOnce(new Error("Unavailable"));
    const { result } = mount("slack", { step: "app" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(result.current.error).toContain("permissions"));
    expect(mocks.updateClient).not.toHaveBeenCalled();
    expect(result.current.state.step).toBe("app");
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.step).toBe("credentials"));
    expect(mocks.revoke).toHaveBeenCalledTimes(2);
    expect(mocks.updateClient).toHaveBeenCalledTimes(1);
  });

  it("updates Slack permissions and revokes grants on only the target issuer before reauthorization", async () => {
    const all = scopesFor(initialState("slack"));
    saved("slack", all);
    mocks.sessions.mockImplementation(async () =>
      pages([
        { id: "own-grant", userSessionIssuerId: "project-issuer" },
        { id: "other-issuer", userSessionIssuerId: "other-issuer" },
      ]),
    );
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    await waitFor(() => expect(result.current.pending).toBeNull());
    act(() => result.current.signIn());
    await waitFor(() =>
      expect(popup.location.href).toContain("/connect/first-party"),
    );
    expect(mocks.updateClient).toHaveBeenCalledWith({
      updateRemoteSessionClientForm: {
        id: "client",
        scope: all.filter((scope) => !scope.includes(":write")),
      },
    });
    expect(mocks.sessions).toHaveBeenCalledWith({
      remoteSessionClientId: "client",
    });
    expect(mocks.revoke).toHaveBeenCalledExactlyOnceWith({ id: "own-grant" });
    expect(result.current.state.tested).toBe(false);
  });

  it("ignores a connection verification that finishes after cancelling sign-in", async () => {
    saved("slack", scopesFor(initialState("slack")));
    let finish!: (value: unknown) => void;
    mocks.probe.mockImplementation(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    );
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    await waitFor(() => expect(mocks.probe).toHaveBeenCalled());
    act(() => result.current.cancelSignIn());
    await act(async () =>
      finish({ ok: true, value: { status: "ready", toolCount: 2 } }),
    );
    expect(result.current.pending).toBeNull();
    expect(result.current.state.authorized).toBe(false);
    expect(result.current.state.tested).toBe(false);
  });

  it("refuses changing a shared Slack app connection without altering the permission selection", async () => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://mcp.slack.com",
          remoteSessionClientId: "client",
          serverCount: 2,
        },
      ],
    });
    const { result } = mount("slack", { step: "app" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() =>
      result.current.changeField({
        field: "access",
        value: "read",
      }),
    );
    expect(result.current.recovery).toBe("settings");
    expect(result.current.state.values.access).toBe("all");
    expect(mocks.updateClient).not.toHaveBeenCalled();
    expect(mocks.revoke).not.toHaveBeenCalled();
  });

  it("keeps a failed backend sign-in verification in the sign-in step", async () => {
    saved("slack");
    mocks.probe.mockResolvedValue({
      ok: true,
      value: {
        status: "failed",
        code: "provider_unavailable",
        message: "Provider unavailable. Retry.",
      },
    });
    vi.mocked(window.open).mockReturnValue({
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    } as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(result.current.pending).toBeNull());
    expect(result.current.errorStep).toBe("signin");
    expect(result.current.error).toBe(
      "Couldn’t verify Slack sign-in. Try again.",
    );
    expect(result.current.state.authorized).toBe(false);
  });

  it("places a blocked-popup error on sign-in", async () => {
    saved("slack");
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    expect(result.current.errorStep).toBe("signin");
    expect(result.current.error).toContain("Allow pop-ups");
    expect(result.current.state.authorized).toBe(false);
  });

  it("uses the server test API with the exact target and dashboard session", async () => {
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.state.tested).toBe(true));
    expect(mocks.probe).toHaveBeenCalledWith(
      expect.anything(),
      { testServerConnectionRequestBody: { mcpServerId: server.id } },
      {
        projectSlugHeaderGramProject: "example-project",
        sessionHeaderGramSession: "dashboard-session",
      },
      { timeoutMs: 30000 },
    );
    expect(result.current.toolCount).toBe(2);
  });

  it.each(["authorization_required", "configuration_required", "failed"])(
    "keeps %s tests incomplete with a client-owned recovery message",
    async (status) => {
      mocks.probe.mockResolvedValue({
        ok: true,
        value: {
          status,
          code: "provider_unavailable",
          message: "Try signing in again.",
        },
      });
      const { result } = mount("slack", { step: "test", authorized: true });
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.testConnection());
      await waitFor(() =>
        expect(result.current.error).toBe(
          status === "authorization_required"
            ? "Sign in to Slack, then test the connection again."
            : status === "configuration_required"
              ? "Review this server’s user identity settings before continuing."
              : "Couldn’t test the Slack connection. Review app permissions and try again.",
        ),
      );
      expect(result.current.state.tested).toBe(false);
      expect(result.current.toolCount).toBeNull();
      expect(result.current.errorStep).toBe("test");
      if (status === "authorization_required")
        expect(result.current.state.authorized).toBe(false);
    },
  );

  it("recovers from a network failure without showing raw errors or retaining a previous pass", async () => {
    mocks.probe.mockResolvedValueOnce({
      ok: false,
      error: new Error("sensitive upstream details"),
    });
    const { result } = mount("slack", {
      step: "test",
      authorized: true,
      tested: true,
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(result.current.error).not.toContain("sensitive");
    expect(result.current.state.tested).toBe(false);
    await waitFor(() => expect(result.current.pending).toBeNull());
    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.state.tested).toBe(true));
    expect(result.current.error).toBeNull();
    expect(result.current.toolCount).toBe(2);
  });

  it("does not treat a malformed ready result as a pass", async () => {
    mocks.probe.mockResolvedValue({
      ok: true,
      value: { status: "ready", code: "ready", message: "" },
    });
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(result.current.state.tested).toBe(false);
  });
});

it("does not wait on cached credential offers for manual providers", async () => {
  const { result } = mount("salesforce", { step: "begin" });
  const cache = clients.at(-1)!;
  await act(async () => {
    cache.setQueryData(
      queryKeyMcpServerAuthentication({ mcpServerId: server.id }),
      {
        clients: [
          {
            enabled: true,
            remoteSessionClientId: "personal-client",
            servers: [{ id: server.id }],
          },
        ],
      },
    );
  });

  await waitFor(() => expect(result.current.loading).toBe(false));
});

it("invalidates verification when Settings updates the canonical client cache", async () => {
  saved("slack", scopesFor(initialState("slack")));
  const { result } = mount("slack", { step: "test" });
  await waitFor(() => expect(result.current.loading).toBe(false));
  act(() => result.current.testConnection());
  await waitFor(() => expect(result.current.state.tested).toBe(true));
  const cache = clients.at(-1)!;
  const key = queryKeyRemoteSessionClient({ id: "client" });
  expect(cache.getQueryData(key)).toBeDefined();
  await act(async () => {
    cache.setQueryData(key, {
      ...cache.getQueryData<object>(key),
      id: "client",
      scope: scopesFor({ values: { access: "read" } }),
      updatedAt: new Date(),
    });
  });
  await waitFor(() => expect(result.current.state.tested).toBe(false));
  expect(result.current.state.authorized).toBe(false);
});

it("starts a fresh configuration read after an identity change even if the previous read is pending", async () => {
  let finishOld!: (value: {
    associations: {
      issuerUrl: string;
      remoteSessionClientId: string;
      serverCount: number;
    }[];
  }) => void;
  mocks.associations.mockReturnValueOnce(
    new Promise((resolve) => {
      finishOld = resolve;
    }),
  );
  mocks.associations.mockResolvedValue({ associations: [] });
  const hook = mount("slack");
  await waitFor(() => expect(mocks.associations).toHaveBeenCalledTimes(1));
  hook.rerender({
    mcpServer: { ...server, userSessionIssuerId: "replacement-issuer" },
  });
  await waitFor(() => expect(mocks.associations).toHaveBeenCalledTimes(2));
  await act(async () =>
    finishOld({
      associations: [
        {
          issuerUrl: "https://mcp.slack.com",
          remoteSessionClientId: "old-client",
          serverCount: 1,
        },
      ],
    }),
  );
  await waitFor(() => expect(hook.result.current.loading).toBe(false));
  expect(hook.result.current.state.saved).toBe(false);
  expect(mocks.client).not.toHaveBeenCalled();
});

it.each(["network", "diagnostic"] as const)(
  "restarts sign-in after a %s failure while the previous tab is still open",
  async (failure) => {
    saved("slack", scopesFor(initialState("slack")));
    mocks.probe.mockResolvedValueOnce(
      failure === "network"
        ? { ok: false, error: new Error("Connection interrupted") }
        : {
            ok: true,
            value: {
              status: "failed",
              code: "provider_unavailable",
              message: "",
            },
          },
    );
    const previous = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    const replacement = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open)
      .mockReturnValueOnce(previous as unknown as Window)
      .mockReturnValueOnce(replacement as unknown as Window);
    const { result } = mount("slack", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    await waitFor(() => expect(result.current.error).toContain("Try again"));
    expect(result.current.pending).toBeNull();
    expect(previous.close).not.toHaveBeenCalled();
    const readsBeforeRetry = mocks.associations.mock.calls.length;

    act(() => result.current.signIn());

    expect(previous.close).toHaveBeenCalledTimes(1);
    expect(window.open).toHaveBeenCalledTimes(2);
    await waitFor(() =>
      expect(replacement.location.href).toBe(
        "https://platform.example/mcp/demo-endpoint/connect/first-party",
      ),
    );
    expect(mocks.associations.mock.calls.length).toBeGreaterThan(
      readsBeforeRetry,
    );
    await waitFor(() => expect(result.current.state.authorized).toBe(true));
    expect(result.current.state.tested).toBe(false);
    expect(result.current.error).toBeNull();
  },
);

describe("GitHub real setup actions", () => {
  it.each(["new", "existing"])(
    "saves either app path with GitHub metadata (%s)",
    async (appChoice) => {
      mocks.provider.mockRejectedValue({ statusCode: 404 });
      const s = initialState("github");
      const { result } = mount("github", {
        step: "credentials",
        values: {
          ...s.values,
          org: "example-org",
          appChoice,
          clientId: "app-id",
          clientSecret: "secret",
        },
      });
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.state.saved).toBe(true));
      expect(mocks.commit).toHaveBeenCalledWith({
        commitServerIdentityConfigurationForm: expect.objectContaining({
          targetServerOnly: true,
          createProvider: expect.objectContaining({
            issuer: "https://github.com/login/oauth",
            authorizationEndpoint: "https://github.com/login/oauth/authorize",
            tokenEndpoint: "https://github.com/login/oauth/access_token",
            authorizationResponseIssParameterSupported: true,
          }),
          clientConfiguration: expect.objectContaining({
            clientId: "app-id",
            clientSecret: "secret",
            scope: [],
          }),
        }),
      });
    },
  );
  it("verifies first-party sign-in separately from testing and avoids Slack scope mutations", async () => {
    saved("github", ["offline_access"]);
    const popup = {
      closed: false,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const s = initialState("github");
    const { result } = mount("github", {
      step: "test",
      values: { ...s.values, org: "example-org" },
    });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    await waitFor(() =>
      expect(popup.location.href).toBe(
        "https://platform.example/mcp/demo-endpoint/connect/first-party",
      ),
    );
    await waitFor(() => expect(result.current.state.authorized).toBe(true));
    expect(result.current.state.tested).toBe(false);
    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.state.tested).toBe(true));
    expect(result.current.toolCount).toBe(2);
    expect(mocks.updateClient).not.toHaveBeenCalled();
    expect(mocks.revoke).not.toHaveBeenCalled();
    expect(mocks.sessions).not.toHaveBeenCalled();
    act(() =>
      result.current.changeField({
        field: "appChoice",
        value: "existing",
      }),
    );
    expect([
      result.current.state.saved,
      result.current.state.authorized,
      result.current.state.tested,
    ]).toEqual([false, false, false]);
    expect(result.current.toolCount).toBeNull();
  });
});

describe("Slack permission choice hydration", () => {
  it("preserves a retained read-only choice after a failed scope update and retries it after reopening", async () => {
    const key = "failed-read-only-choice";
    const allScopes = scopesFor(initialState("slack"));
    const readScopes = scopesFor({ values: { access: "read" } });
    saved("slack", allScopes);
    mocks.updateClient.mockRejectedValueOnce(new Error("Scope update failed"));
    const first = mount("slack", { step: "app" });
    await waitFor(() => expect(first.result.current.state.saved).toBe(true));
    act(() =>
      first.result.current.changeField({ field: "access", value: "read" }),
    );
    await waitFor(() =>
      expect(first.result.current.error).toContain("permissions"),
    );
    saveProviderProgress(key, first.result.current.state);
    first.unmount();

    const reopened = mount("slack", loadProviderProgress("slack", key));
    await waitFor(() => expect(reopened.result.current.state.saved).toBe(true));
    expect(reopened.result.current.state.values.access).toBe("read");
    expect(reopened.result.current.state.configChanged).toBe(true);
    expect(reopened.result.current.state.authorized).toBe(false);
    expect(reopened.result.current.state.tested).toBe(false);
    expect(mocks.updateClient).toHaveBeenCalledTimes(1);

    act(() => reopened.result.current.next());
    await waitFor(() => expect(mocks.updateClient).toHaveBeenCalledTimes(2));
    expect(mocks.updateClient).toHaveBeenLastCalledWith({
      updateRemoteSessionClientForm: { id: "client", scope: readScopes },
    });
    await waitFor(() =>
      expect(reopened.result.current.state.step).toBe("credentials"),
    );
    expect(reopened.result.current.state.values.access).toBe("read");
    sessionStorage.removeItem(key);
  });

  it("keeps an access choice made while saved configuration is loading", async () => {
    saved("slack", scopesFor(initialState("slack")));
    let finish!: (client: { id: string; scope: string[] }) => void;
    mocks.client.mockReturnValueOnce(
      new Promise((resolve) => {
        finish = resolve;
      }),
    );
    const { result } = mount("slack", { step: "app" });
    await waitFor(() => expect(mocks.client).toHaveBeenCalled());
    act(() => result.current.changeField({ field: "access", value: "read" }));
    await act(async () =>
      finish({ id: "client", scope: scopesFor(initialState("slack")) }),
    );
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.state.values.access).toBe("read");
    expect(mocks.updateClient).not.toHaveBeenCalled();
  });

  it("does not mark matching retained permissions as changed", async () => {
    const key = "matching-read-only-choice";
    const initial = initialState("slack");
    saved("slack", scopesFor({ values: { access: "read" } }));
    saveProviderProgress(key, {
      ...initial,
      accessChosen: true,
      values: { ...initial.values, access: "read" },
    });
    const { result } = mount("slack", loadProviderProgress("slack", key));
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.state.values.access).toBe("read");
    expect(result.current.state.accessChosen).toBe(true);
    expect(result.current.state.configChanged).toBe(false);
    expect(mocks.updateClient).not.toHaveBeenCalled();
    sessionStorage.removeItem(key);
  });

  it("hydrates backend permissions when there is no retained or edited access choice", async () => {
    saved("slack", scopesFor({ values: { access: "read" } }));
    const { result } = mount("slack", { step: "app" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.state.values.access).toBe("read");
    expect(result.current.state.configChanged).toBe(false);
    expect(result.current.state.accessChosen).toBe(false);
    expect(mocks.updateClient).not.toHaveBeenCalled();
  });
});

describe("Salesforce shared actions", () => {
  it("reopens a clean revision 4 install with its saved client", async () => {
    const key = "salesforce-revision-4-reopen";
    const source = {
      url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
      instanceUrl: "",
    };
    const fingerprint = providerSourceFingerprint(
      server.remoteMcpServerId,
      source,
    );
    sessionStorage.setItem(
      key,
      JSON.stringify({
        revision: 4,
        step: "test",
        done: ["begin", "choices", "credentials"],
        values: {
          environment: "production",
          salesforceServer: "sobject-reads",
          salesforceDomain: "",
          configurationPending: false,
          sourceFingerprint: fingerprint,
        },
      }),
    );
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://login.salesforce.com",
          remoteSessionClientId: "client",
          serverCount: 1,
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "client",
      clientId: "consumer-key",
      callbackUrl: "https://old.example/callback",
      tokenEndpointAuthMethod: "client_secret_post",
      scope: ["mcp_api", "refresh_token"],
    });
    const restored = loadProviderProgress(
      "salesforce",
      key,
      initialState("salesforce").values,
      fingerprint,
    );
    const mounted = mount("salesforce", restored, source);
    await waitFor(() => expect(mounted.result.current.state.saved).toBe(true));
    expect(mounted.result.current.state.configChanged).toBe(false);
    expect(mounted.result.current.state.step).toBe("begin");
    expect(mounted.result.current.callbackUrl).toBe(
      "https://old.example/callback",
    );
    sessionStorage.removeItem(key);
  });

  it("hydrates externally selected My Domain endpoints and clears the domain when returning to a standard endpoint", async () => {
    const source = {
      url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
      instanceUrl: "",
    };
    const mounted = mount("salesforce", {}, source);
    await waitFor(() => expect(mounted.result.current.loading).toBe(false));
    mounted.rerender({
      mcpServer: server,
      currentSource: {
        ...source,
        url: "https://api.salesforce.com/platform/mcp/v1/d/example--uat/sandbox/platform/sobject-all",
      },
    });
    await waitFor(() =>
      expect(mounted.result.current.state.values.salesforceDomain).toBe(
        "https://example--uat.sandbox.my.salesforce.com",
      ),
    );
    expect(mounted.result.current.state.values.environment).toBe("sandbox");
    expect(mounted.result.current.state.values.salesforceServer).toBe(
      "sobject-all",
    );
    mounted.rerender({ mcpServer: server, currentSource: source });
    await waitFor(() =>
      expect(mounted.result.current.state.values.salesforceDomain).toBe(""),
    );
    expect(mounted.result.current.state.values.environment).toBe("production");
    expect(mounted.result.current.state.saved).toBe(false);
  });
  it.each([
    [
      "production",
      "sobject-mutations",
      "platform/sobject-mutations",
      "https://login.salesforce.com",
      "",
    ],
    [
      "sandbox",
      "data360",
      "data/sandbox/data360",
      "https://test.salesforce.com",
      "",
    ],
    [
      "sandbox",
      "sobject-reads",
      "d/example--uat/sandbox/platform/sobject-reads",
      "https://example--uat.sandbox.my.salesforce.com",
      "example--uat.sandbox.my.salesforce.com",
    ],
    [
      "production",
      "sobject-reads",
      "d/example-dev-ed/develop/platform/sobject-reads",
      "https://example-dev-ed.develop.my.salesforce.com",
      "https://example-dev-ed.develop.my.salesforce-setup.com/",
    ],
  ])(
    "registers the %s OAuth provider and saves a registered-agent client",
    async (environment, salesforceServer, path, issuer, salesforceDomain) => {
      mocks.provider.mockRejectedValue({ statusCode: 404 });
      const s = initialState("salesforce");
      const { result } = mount("salesforce", {
        step: "credentials",
        values: {
          ...s.values,
          environment,
          salesforceServer,
          salesforceDomain,
          clientId: "key",
        },
      });
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.state.saved).toBe(true));
      expect(mocks.updateRemote).toHaveBeenCalledWith({
        updateServerForm: {
          id: "upstream",
          url: `https://api.salesforce.com/platform/mcp/v1/${path}`,
        },
      });
      expect(mocks.commit).toHaveBeenCalledWith({
        commitServerIdentityConfigurationForm: expect.objectContaining({
          mcpServerId: server.id,
          targetServerOnly: true,
          clientMode: "manual",
          createProvider: expect.objectContaining({
            issuer,
            authorizationEndpoint: `${issuer}/services/oauth2/authorize`,
            tokenEndpoint: `${issuer}/services/oauth2/token`,
          }),
          clientConfiguration: {
            clientId: "key",
            clientSecret: "secret",
            tokenEndpointAuthMethod: "client_secret_post",
            scope: ["mcp_api", "refresh_token"],
          },
        }),
      });
      expect(result.current.state.authorized).toBe(false);
      expect(result.current.state.tested).toBe(false);
    },
  );
  it.each([
    { integration: "hosted", instanceUrl: "https://example.my.salesforce.com" },
  ])(
    "refuses an undocumented retained Salesforce choice without writes: %j",
    async (values) => {
      const initial = initialState("salesforce");
      const { result } = mount("salesforce", {
        step: "credentials",
        values: { ...initial.values, ...values, clientId: "key" },
      });
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() =>
        expect(result.current.state.errors.salesforceServer).toBeTruthy(),
      );
      expect(result.current.state.saved).toBe(false);
      expect(mocks.updateRemote).not.toHaveBeenCalled();
      expect(mocks.createHeader).not.toHaveBeenCalled();
      expect(mocks.commit).not.toHaveBeenCalled();
    },
  );
  it("does not bind credentials after a configuration write fails and supports retry", async () => {
    mocks.updateRemote.mockRejectedValueOnce(new Error("unavailable"));
    const s = initialState("salesforce");
    const { result } = mount("salesforce", {
      step: "credentials",
      values: { ...s.values, environment: "sandbox", clientId: "key" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(mocks.commit).not.toHaveBeenCalled();
    expect(result.current.state.saved).toBe(false);
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
  });
  it("refuses an Authorization header and shared source changes", async () => {
    mocks.headers.mockResolvedValue({
      headers: [{ id: "auth", name: "authorization", isSecret: true }],
    });
    const s = initialState("salesforce");
    const { result } = mount("salesforce", {
      step: "credentials",
      values: { ...s.values, environment: "sandbox", clientId: "key" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(mocks.commit).not.toHaveBeenCalled();
    expect(mocks.updateRemote).not.toHaveBeenCalled();
    expect(result.current.recovery).toBe("settings");
  });
});

describe("Salesforce target changes", () => {
  it("rejects a rebound wrapper before changing its old source", async () => {
    mocks.server.mockResolvedValue({
      ...server,
      remoteMcpServerId: "another-upstream",
    });
    const s = initialState("salesforce");
    const { result } = mount("salesforce", {
      step: "credentials",
      values: { ...s.values, environment: "sandbox", clientId: "key" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(mocks.updateRemote).not.toHaveBeenCalled();
    expect(mocks.commit).not.toHaveBeenCalled();
  });
  it("uses distinct provider slugs for production and sandbox", async () => {
    const slugs: string[] = [];
    for (const values of [
      { environment: "production" },
      { environment: "sandbox" },
    ]) {
      mocks.remote.mockResolvedValue({
        id: "upstream",
        url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
      });
      mocks.provider.mockRejectedValue({ statusCode: 404 });
      const s = initialState("salesforce");
      const mounted = mount("salesforce", {
        step: "credentials",
        values: { ...s.values, ...values, clientId: "key" },
      });
      await waitFor(() => expect(mounted.result.current.loading).toBe(false));
      act(() => mounted.result.current.next());
      await waitFor(() =>
        expect(mounted.result.current.state.saved).toBe(true),
      );
      slugs.push(
        mocks.commit.mock.lastCall![0].commitServerIdentityConfigurationForm
          .createProvider.slug,
      );
      mounted.unmount();
    }
    expect(new Set(slugs).size).toBe(2);
  });
  it("restores the original source after a failed credential commit and keeps the pending draft", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://login.salesforce.com",
          remoteSessionClientId: "old",
          serverCount: 1,
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "old",
      clientId: "old-key",
      callbackUrl: "https://platform.example/callback",
    });
    mocks.commit.mockRejectedValue(new Error("save failed"));
    const s = initialState("salesforce");
    const source = {
      url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
      instanceUrl: "",
    };
    const mounted = mount(
      "salesforce",
      {
        step: "credentials",
        values: {
          ...s.values,
          salesforceServer: "sobject-all",
          clientId: "replacement-key",
        },
      },
      source,
    );
    await waitFor(() => expect(mounted.result.current.loading).toBe(false));
    act(() => mounted.result.current.next());
    await waitFor(() => expect(mounted.result.current.error).toBeTruthy());
    expect((await mocks.remote()).url).toBe(source.url);
    expect(mocks.updateRemote).toHaveBeenLastCalledWith({
      updateServerForm: { id: "upstream", url: source.url },
    });
    mounted.rerender({ mcpServer: server, currentSource: source });
    await waitFor(() => expect(mounted.result.current.loading).toBe(false));
    await waitFor(() =>
      expect(mounted.result.current.state.configChanged).toBe(true),
    );
    expect(mounted.result.current.state.saved).toBe(false);
  });
});

describe("Salesforce source safeguards", () => {
  it("refuses to change a source shared with another MCP server", async () => {
    mocks.linkedServers.mockResolvedValue({
      mcpServers: [server, { ...server, id: "other-server" }],
    });
    const s = initialState("salesforce");
    const { result } = mount("salesforce", {
      step: "credentials",
      values: { ...s.values, environment: "sandbox", clientId: "key" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(mocks.updateRemote).not.toHaveBeenCalled();
    expect(mocks.commit).not.toHaveBeenCalled();
    expect(result.current.recovery).toBe("settings");
  });

  it("rejects a late successful test after the upstream source changes externally", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://login.salesforce.com",
          remoteSessionClientId: "client",
          serverCount: 1,
        },
      ],
    });
    mocks.client.mockResolvedValue({ id: "client", clientId: "key" });
    let finish!: (value: unknown) => void;
    mocks.probe.mockReturnValue(
      new Promise((resolve) => {
        finish = resolve;
      }),
    );
    const source = {
      url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
      instanceUrl: "",
    };
    const mounted = mount("salesforce", { step: "test" }, source);
    await waitFor(() => expect(mounted.result.current.state.saved).toBe(true));
    act(() => mounted.result.current.testConnection());
    await waitFor(() => expect(mocks.probe).toHaveBeenCalled());
    mounted.rerender({
      mcpServer: server,
      currentSource: {
        ...source,
        url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-all",
      },
    });
    await act(async () =>
      finish({
        ok: true,
        value: { status: "ready", code: "ready", toolCount: 4 },
      }),
    );
    expect(mounted.result.current.state.tested).toBe(false);
    expect(mounted.result.current.toolCount).toBeNull();
    expect(mounted.result.current.state.values.salesforceServer).toBe(
      "sobject-all",
    );
  });
  it("requires review of an immutable refreshed source before retrying a conflicted save", async () => {
    const source = {
      url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
      instanceUrl: "",
    };
    const updated = {
      ...source,
      url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-all",
    };
    mocks.remote.mockResolvedValue({ id: "upstream", ...updated });
    const s = initialState("salesforce");
    const mounted = mount(
      "salesforce",
      { step: "credentials", values: { ...s.values, clientId: "key" } },
      source,
    );
    await waitFor(() => expect(mounted.result.current.loading).toBe(false));
    act(() => mounted.result.current.next());
    await waitFor(() => expect(mounted.result.current.error).toBeTruthy());
    expect(mocks.commit).not.toHaveBeenCalled();
    mounted.rerender({ mcpServer: server, currentSource: updated });
    await waitFor(() => expect(mounted.result.current.loading).toBe(false));
    expect(mounted.result.current.state.step).toBe("choices");
    expect(mounted.result.current.state.values.salesforceServer).toBe(
      "sobject-all",
    );
    expect(mounted.result.current.state.values.clientId).toBe("");
    act(() =>
      mounted.result.current.changeField({
        field: "clientId",
        value: "reviewed-key",
      }),
    );
    act(() =>
      mounted.result.current.changeField({
        field: "clientSecret",
        value: "reviewed-secret",
      }),
    );
    act(() =>
      mounted.result.current.dispatch({ type: "goto", step: "credentials" }),
    );
    act(() => mounted.result.current.next());
    await waitFor(() => expect(mounted.result.current.state.saved).toBe(true));
    expect(mocks.updateRemote).not.toHaveBeenCalled();
  });
});

describe("Snowflake shared actions", () => {
  const oldUrl =
    "https://example.snowflakecomputing.com/api/v2/databases/OLD/schemas/PUBLIC/mcp-servers/MCP";
  const values = {
    ...initialState("snowflake").values,
    host: "example.snowflakecomputing.com",
    database: "APP",
    schema: "PUBLIC",
    serverName: "MCP",
    clientId: "app-id",
    clientSecret: "app-secret",
  };

  it.each([{ scope: [] }, { scope: ["session:role:OTHER"] }])(
    "requires corrected credentials for saved Snowflake scopes $scope",
    async ({ scope }) => {
      const url = oldUrl.replace("/OLD/", "/APP/");
      mocks.remote.mockResolvedValue({ id: "upstream", url });
      mocks.associations.mockResolvedValue({
        associations: [
          {
            issuerUrl: "https://example.snowflakecomputing.com",
            remoteSessionClientId: "client",
            serverCount: 1,
          },
        ],
      });
      mocks.client.mockResolvedValue({
        id: "client",
        clientId: "saved-app",
        scope,
        callbackUrl: "https://platform.example/callback",
      });
      const { result } = mount(
        "snowflake",
        { step: "test", values: { ...values, clientId: "", clientSecret: "" } },
        { url, instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      expect(result.current.state.saved).toBe(false);
      await waitFor(() =>
        expect(result.current.state.configChanged).toBe(true),
      );
      act(() => {
        result.current.signIn();
        result.current.testConnection();
      });
      expect(window.open).not.toHaveBeenCalled();
      expect(mocks.probe).not.toHaveBeenCalled();
    },
  );
  it("invalidates a restored Snowflake client when its saved scopes change", async () => {
    const url = oldUrl.replace("/OLD/", "/APP/");
    mocks.remote.mockResolvedValue({ id: "upstream", url });
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://example.snowflakecomputing.com",
          remoteSessionClientId: "client",
          serverCount: 1,
        },
      ],
    });
    const client = {
      id: "client",
      clientId: "saved-app",
      scope: ["session:role:all"],
      callbackUrl: "https://platform.example/callback",
    };
    mocks.client.mockResolvedValue(client);
    const { result } = mount(
      "snowflake",
      { step: "test", values: { ...values, clientId: "", clientSecret: "" } },
      { url, instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.state.configChanged).toBe(false);
    act(() => {
      clients
        .at(-1)
        ?.setQueryData(queryKeyRemoteSessionClient({ id: "client" }), {
          ...client,
          scope: ["session:role:OTHER"],
        });
    });
    await waitFor(() => expect(result.current.state.saved).toBe(false));
    expect(result.current.state.configChanged).toBe(true);
    act(() => result.current.signIn());
    expect(window.open).not.toHaveBeenCalled();
  });
  it("saves the native endpoint and confidential account OAuth configuration", async () => {
    mocks.remote.mockResolvedValue({ id: "upstream", url: oldUrl });
    mocks.provider.mockRejectedValue({ statusCode: 404 });
    const { result } = mount(
      "snowflake",
      { step: "credentials", values },
      { url: oldUrl, instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(mocks.updateRemote).toHaveBeenCalledWith({
      updateServerForm: {
        id: "upstream",
        url: oldUrl.replace("/OLD/", "/APP/"),
      },
    });
    expect(mocks.commit).toHaveBeenCalledWith({
      commitServerIdentityConfigurationForm: expect.objectContaining({
        targetServerOnly: true,
        createProvider: expect.objectContaining({
          issuer: "https://example.snowflakecomputing.com",
          authorizationEndpoint:
            "https://example.snowflakecomputing.com/oauth/authorize",
          tokenEndpoint:
            "https://example.snowflakecomputing.com/oauth/token-request",
          tokenEndpointAuthMethodsSupported: ["client_secret_post"],
        }),
        clientConfiguration: {
          clientId: "app-id",
          clientSecret: "app-secret",
          tokenEndpointAuthMethod: "client_secret_post",
          scope: ["session:role:all"],
        },
      }),
    });
    expect(mocks.createHeader).not.toHaveBeenCalled();
    expect(result.current.state.values.clientSecret).toBe("");
    expect(result.current.state.authorized).toBe(false);
  });
  it.each([false, true])(
    "finishes the catalog handoff after committing credentials (failure=%s)",
    async (fails) => {
      mocks.remote.mockResolvedValue({ id: "upstream", url: oldUrl });
      mocks.provider.mockRejectedValue({ statusCode: 404 });
      const onConfigured = vi.fn<() => Promise<void>>();
      if (fails)
        onConfigured.mockRejectedValue(new Error("Gateway unavailable"));
      else onConfigured.mockResolvedValue();
      const { result } = mount(
        "snowflake",
        { step: "credentials", values },
        { url: oldUrl, instanceUrl: "" },
        onConfigured,
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(onConfigured).toHaveBeenCalledOnce());
      expect(mocks.commit.mock.invocationCallOrder[0]).toBeLessThan(
        onConfigured.mock.invocationCallOrder[0]!,
      );
      if (fails) {
        await waitFor(() =>
          expect(result.current.error).toContain(
            "credentials were saved, but the connection handoff",
          ),
        );
        expect(result.current.error).not.toContain("Check the app details");
        expect(result.current.state.saved).toBe(false);
      } else await waitFor(() => expect(result.current.state.saved).toBe(true));
    },
  );
  it.each(["shared source", "external edit", "authorization header"])(
    "refuses a save after %s",
    async (reason) => {
      mocks.remote.mockResolvedValue({
        id: "upstream",
        url:
          reason === "external edit"
            ? oldUrl.replace("/OLD/", "/OTHER/")
            : oldUrl,
      });
      if (reason === "shared source")
        mocks.linkedServers.mockResolvedValue({
          mcpServers: [server, { ...server, id: "other-server" }],
        });
      if (reason === "authorization header")
        mocks.headers.mockResolvedValue({
          headers: [{ name: "Authorization", value: "redacted" }],
        });
      const { result } = mount(
        "snowflake",
        { step: "credentials", values },
        { url: oldUrl, instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.error).toBeTruthy());
      expect(mocks.commit).not.toHaveBeenCalled();
      expect(mocks.updateRemote).not.toHaveBeenCalled();
      expect(result.current.recovery).toBe("settings");
    },
  );
});

describe("Salesforce review recovery", () => {
  it("keeps a superseded credential save locked until the old request settles", async () => {
    let rejectCommit!: (error: Error) => void;
    mocks.commit.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectCommit = reject;
        }),
    );
    const state = initialState("salesforce");
    const mounted = mount("salesforce", {
      step: "credentials",
      values: { ...state.values, environment: "sandbox", clientId: "key" },
    });
    await waitFor(() => expect(mounted.result.current.loading).toBe(false));
    act(() => mounted.result.current.next());
    await waitFor(() => expect(mocks.commit).toHaveBeenCalledOnce());
    mounted.rerender({
      mcpServer: server,
      currentSource: {
        url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-all",
        instanceUrl: "",
      },
    });
    expect(mounted.result.current.pending).toBe("save");
    act(() => {
      mounted.result.current.next();
      mounted.result.current.signIn();
      mounted.result.current.testConnection();
    });
    expect(mocks.commit).toHaveBeenCalledOnce();
    expect(mocks.probe).not.toHaveBeenCalled();
    await act(async () => rejectCommit(new Error("old request rejected")));
    await waitFor(() => expect(mounted.result.current.pending).toBeNull());
    expect(mounted.result.current.state.saved).toBe(false);
  });
  it("refuses rollback if another server began sharing the source during credential commit", async () => {
    mocks.commit.mockImplementationOnce(async () => {
      mocks.linkedServers.mockResolvedValue({
        mcpServers: [server, { ...server, id: "new-wrapper" }],
      });
      throw new Error("commit failed");
    });
    const state = initialState("salesforce");
    const { result } = mount("salesforce", {
      step: "credentials",
      values: { ...state.values, environment: "sandbox", clientId: "key" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() =>
      expect(result.current.error).toContain("partially saved"),
    );
    expect(mocks.updateRemote).toHaveBeenCalledTimes(1);
    expect((await mocks.remote()).url).toContain(
      "sandbox/platform/sobject-reads",
    );
    expect(result.current.recovery).toBe("settings");
  });

  it("compensates a rejected commit after its own upstream query refresh during save", async () => {
    let rejectCommit!: (error: Error) => void;
    mocks.commit.mockImplementationOnce(
      () =>
        new Promise((_resolve, reject) => {
          rejectCommit = reject;
        }),
    );
    const source = {
      url: "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads",
      instanceUrl: "",
    };
    const selected =
      "https://api.salesforce.com/platform/mcp/v1/sandbox/platform/sobject-reads";
    const state = initialState("salesforce");
    const mounted = mount(
      "salesforce",
      {
        step: "credentials",
        values: { ...state.values, environment: "sandbox", clientId: "key" },
      },
      source,
    );
    await waitFor(() => expect(mounted.result.current.loading).toBe(false));
    act(() => mounted.result.current.next());
    await waitFor(() => expect(mocks.commit).toHaveBeenCalled());
    mounted.rerender({
      mcpServer: server,
      currentSource: { ...source, url: selected },
    });
    expect(mounted.result.current.state.values.clientId).toBe("key");
    await act(async () => rejectCommit(new Error("commit rejected")));
    await waitFor(() =>
      expect(mounted.result.current.error).toContain(
        "Couldn’t save Salesforce",
      ),
    );
    expect((await mocks.remote()).url).toBe(source.url);
    expect(mounted.result.current.state.saved).toBe(false);
  });

  it("restores the native URL after credential rejection and preserves unrelated headers", async () => {
    const url =
      "https://api.salesforce.com/platform/mcp/v1/platform/sobject-reads";
    const original = {
      id: "deployment",
      name: "X-Deployment",
      description: "Keep this description",
      value: "production",
      isRequired: false,
      isSecret: false,
    };
    mocks.remote.mockResolvedValue({ id: "upstream", url });
    mocks.headers.mockResolvedValue({ headers: [original] });
    mocks.commit.mockRejectedValueOnce(new Error("credential commit conflict"));
    const state = initialState("salesforce");
    const { result } = mount(
      "salesforce",
      {
        step: "credentials",
        values: {
          ...state.values,
          environment: "sandbox",
          clientId: "replacement",
        },
      },
      { url, instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect((await mocks.remote()).url).toBe(url);
    expect((await mocks.headers()).headers).toEqual([original]);
    expect(mocks.updateHeader).not.toHaveBeenCalled();
    expect(mocks.deleteHeader).not.toHaveBeenCalled();
    expect(result.current.state.saved).toBe(false);
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect((await mocks.remote()).url).toContain(
      "sandbox/platform/sobject-reads",
    );
  });
  it("does not overwrite an externally changed source during rollback", async () => {
    const changed =
      "https://api.salesforce.com/platform/mcp/v1/platform/sobject-all";
    mocks.commit.mockImplementation(async () => {
      mocks.remote.mockResolvedValue({ id: "upstream", url: changed });
      throw new Error("save failed");
    });
    const state = initialState("salesforce");
    const { result } = mount("salesforce", {
      step: "credentials",
      values: { ...state.values, environment: "sandbox", clientId: "key" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() =>
      expect(result.current.error).toContain("partially saved"),
    );
    expect((await mocks.remote()).url).toBe(changed);
    expect(mocks.updateRemote).toHaveBeenCalledTimes(1);
    expect(result.current.recovery).toBe("settings");
  });

  it.each(["duplicate", "secret", "request"])(
    "names invalid %s instance headers before saving",
    async (kind) => {
      const header = {
        id: "instance",
        name: "MCP-Instance-URL",
        value: "https://example.my.salesforce.com",
        isSecret: kind === "secret",
        valueFromRequestHeader: kind === "request" ? "X-Instance" : undefined,
      };
      mocks.headers.mockResolvedValue({
        headers:
          kind === "duplicate"
            ? [header, { ...header, id: "other" }]
            : [header],
      });
      const state = initialState("salesforce");
      const { result } = mount("salesforce", {
        step: "credentials",
        values: { ...state.values, clientId: "key" },
      });
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() =>
        expect(result.current.error).toContain("MCP-Instance-URL"),
      );
      expect(result.current.recovery).toBe("settings");
      expect(mocks.commit).not.toHaveBeenCalled();
      expect(mocks.updateRemote).not.toHaveBeenCalled();
    },
  );
});

describe("Snowflake shared actions", () => {
  it.each(["snowflake", "okta"] as const)(
    "keeps an unconfigured %s source disabled without sign-in or connection checks",
    async (provider) => {
      const pendingUrl = accountSetupUrls[provider];
      mocks.remote.mockResolvedValue({ id: "upstream", url: pendingUrl });
      const { result } = mount(
        provider,
        { step: "test" },
        { url: pendingUrl, instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => {
        result.current.signIn();
        result.current.testConnection();
      });
      expect(window.open).not.toHaveBeenCalled();
      expect(mocks.probe).not.toHaveBeenCalled();
      expect(mocks.commit).not.toHaveBeenCalled();
      expect(mocks.updateServer).not.toHaveBeenCalled();
    },
  );

  const oldUrl =
    "https://example.snowflakecomputing.com/api/v2/databases/OLD/schemas/PUBLIC/mcp-servers/MCP";
  const values = {
    ...initialState("snowflake").values,
    host: "example.snowflakecomputing.com",
    database: "APP",
    schema: "PUBLIC",
    serverName: "MCP",
    clientId: "app-id",
    clientSecret: "app-secret",
  };

  it.each(["populated", "duplicate", "secret", "request"])(
    "preserves a %s Salesforce-named header when saving Snowflake",
    async (kind) => {
      const header = {
        id: "unrelated",
        name: "MCP-Instance-URL",
        value: "https://example.my.salesforce.com",
        isSecret: kind === "secret",
        valueFromRequestHeader: kind === "request" ? "X-Instance" : undefined,
      };
      mocks.headers.mockResolvedValue({
        headers:
          kind === "duplicate"
            ? [header, { ...header, id: "other" }]
            : [header],
      });
      mocks.remote.mockResolvedValue({ id: "upstream", url: oldUrl });
      mocks.provider.mockRejectedValue({ statusCode: 404 });
      const { result } = mount(
        "snowflake",
        { step: "credentials", values },
        { url: oldUrl, instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.state.saved).toBe(true));
      expect(mocks.createHeader).not.toHaveBeenCalled();
      expect(mocks.updateHeader).not.toHaveBeenCalled();
      expect(mocks.deleteHeader).not.toHaveBeenCalled();
    },
  );

  it.each([{ scope: [] }, { scope: ["session:role:OTHER"] }])(
    "requires corrected credentials for saved Snowflake scopes $scope",
    async ({ scope }) => {
      const url = oldUrl.replace("/OLD/", "/APP/");
      mocks.remote.mockResolvedValue({ id: "upstream", url });
      mocks.associations.mockResolvedValue({
        associations: [
          {
            issuerUrl: "https://example.snowflakecomputing.com",
            remoteSessionClientId: "client",
            serverCount: 1,
          },
        ],
      });
      mocks.client.mockResolvedValue({
        id: "client",
        clientId: "saved-app",
        scope,
        callbackUrl: "https://platform.example/callback",
      });
      const { result } = mount(
        "snowflake",
        { step: "test", values: { ...values, clientId: "", clientSecret: "" } },
        { url, instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      expect(result.current.state.saved).toBe(false);
      await waitFor(() =>
        expect(result.current.state.configChanged).toBe(true),
      );
      act(() => {
        result.current.signIn();
        result.current.testConnection();
      });
      expect(window.open).not.toHaveBeenCalled();
      expect(mocks.probe).not.toHaveBeenCalled();
    },
  );
  it("invalidates a restored Snowflake client when its saved scopes change", async () => {
    const url = oldUrl.replace("/OLD/", "/APP/");
    mocks.remote.mockResolvedValue({ id: "upstream", url });
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://example.snowflakecomputing.com",
          remoteSessionClientId: "client",
          serverCount: 1,
        },
      ],
    });
    const client = {
      id: "client",
      clientId: "saved-app",
      scope: ["session:role:all"],
      callbackUrl: "https://platform.example/callback",
    };
    mocks.client.mockResolvedValue(client);
    const { result } = mount(
      "snowflake",
      { step: "test", values: { ...values, clientId: "", clientSecret: "" } },
      { url, instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.state.configChanged).toBe(false);
    act(() => {
      clients
        .at(-1)
        ?.setQueryData(queryKeyRemoteSessionClient({ id: "client" }), {
          ...client,
          scope: ["session:role:OTHER"],
        });
    });
    await waitFor(() => expect(result.current.state.saved).toBe(false));
    expect(result.current.state.configChanged).toBe(true);
    act(() => result.current.signIn());
    expect(window.open).not.toHaveBeenCalled();
  });
  it.each([oldUrl, snowflakeSetupUrl])(
    "saves the native endpoint and confidential OAuth from %s",
    async (originalUrl) => {
      mocks.remote.mockResolvedValue({ id: "upstream", url: originalUrl });
      mocks.server.mockResolvedValue({ ...server, visibility: "disabled" });
      mocks.provider.mockRejectedValue({ statusCode: 404 });
      const { result } = mount(
        "snowflake",
        { step: "credentials", values },
        { url: originalUrl, instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.state.saved).toBe(true));
      expect(mocks.updateRemote).toHaveBeenCalledWith({
        updateServerForm: {
          id: "upstream",
          url: oldUrl.replace("/OLD/", "/APP/"),
        },
      });
      expect(mocks.commit).toHaveBeenCalledWith({
        commitServerIdentityConfigurationForm: expect.objectContaining({
          targetServerOnly: true,
          createProvider: expect.objectContaining({
            issuer: "https://example.snowflakecomputing.com",
            authorizationEndpoint:
              "https://example.snowflakecomputing.com/oauth/authorize",
            tokenEndpoint:
              "https://example.snowflakecomputing.com/oauth/token-request",
            tokenEndpointAuthMethodsSupported: ["client_secret_post"],
          }),
          clientConfiguration: {
            clientId: "app-id",
            clientSecret: "app-secret",
            tokenEndpointAuthMethod: "client_secret_post",
            scope: ["session:role:all"],
          },
        }),
      });
      expect(mocks.updateRemote.mock.invocationCallOrder[0]).toBeLessThan(
        mocks.commit.mock.invocationCallOrder[0]!,
      );
      expect(mocks.commit.mock.invocationCallOrder[0]).toBeLessThan(
        mocks.updateServer.mock.invocationCallOrder[0]!,
      );
      expect(mocks.createHeader).not.toHaveBeenCalled();
      expect(result.current.state.values.clientSecret).toBe("");
      expect(result.current.state.authorized).toBe(false);
    },
  );
  it.each([false, true])(
    "finishes the catalog handoff after committing credentials (failure=%s)",
    async (fails) => {
      mocks.remote.mockResolvedValue({ id: "upstream", url: oldUrl });
      mocks.provider.mockRejectedValue({ statusCode: 404 });
      const onConfigured = vi.fn<() => Promise<void>>();
      if (fails)
        onConfigured.mockRejectedValue(new Error("Gateway unavailable"));
      else onConfigured.mockResolvedValue();
      const { result } = mount(
        "snowflake",
        { step: "credentials", values },
        { url: oldUrl, instanceUrl: "" },
        onConfigured,
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(onConfigured).toHaveBeenCalledOnce());
      expect(mocks.commit.mock.invocationCallOrder[0]).toBeLessThan(
        onConfigured.mock.invocationCallOrder[0]!,
      );
      if (fails) {
        await waitFor(() =>
          expect(result.current.error).toContain(
            "credentials were saved, but the connection handoff",
          ),
        );
        expect(result.current.error).not.toContain("Check the app details");
        expect(result.current.state.saved).toBe(false);
      } else await waitFor(() => expect(result.current.state.saved).toBe(true));
    },
  );
  it.each(["shared source", "external edit", "authorization header"])(
    "refuses a save after %s",
    async (reason) => {
      mocks.remote.mockResolvedValue({
        id: "upstream",
        url:
          reason === "external edit"
            ? oldUrl.replace("/OLD/", "/OTHER/")
            : oldUrl,
      });
      if (reason === "shared source")
        mocks.linkedServers.mockResolvedValue({
          mcpServers: [server, { ...server, id: "other-server" }],
        });
      if (reason === "authorization header")
        mocks.headers.mockResolvedValue({
          headers: [{ name: "Authorization", value: "redacted" }],
        });
      const { result } = mount(
        "snowflake",
        { step: "credentials", values },
        { url: oldUrl, instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.error).toBeTruthy());
      expect(mocks.commit).not.toHaveBeenCalled();
      expect(mocks.updateRemote).not.toHaveBeenCalled();
      expect(result.current.recovery).toBe("settings");
    },
  );
});

describe("Okta native OAuth contract", () => {
  it.each(["web", "native"])(
    "saves %s credentials without a scope override, with PKCE and resolved upstream",
    async (appType) => {
      mocks.provider.mockRejectedValue({ statusCode: 404 });
      mocks.remote.mockResolvedValue({
        id: "upstream",
        url: "https://example.okta.com/mcp",
      });
      const values = {
        ...initialState("okta").values,
        oktaOrg: "example.okta.com",
        oktaAppType: appType,
        clientId: "example-client",
        clientSecret: appType === "web" ? "example-secret" : "",
      };
      const { result } = mount(
        "okta",
        { values, step: "credentials" },
        { url: "https://example.okta.com/mcp", instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      act(() => result.current.next());
      await waitFor(() => expect(mocks.commit).toHaveBeenCalled());
      expect(
        mocks.commit.mock.calls[0]![0].commitServerIdentityConfigurationForm,
      ).toMatchObject({
        targetServerOnly: true,
        clientMode: "manual",
        createProvider: {
          issuer: "https://example.okta.com",
          authorizationEndpoint: "https://example.okta.com/oauth2/v1/authorize",
          tokenEndpoint: "https://example.okta.com/oauth2/v1/token",
          codeChallengeMethodsSupported: ["S256"],
        },
        clientConfiguration: {
          clientId: "example-client",
          tokenEndpointAuthMethod:
            appType === "web" ? "client_secret_basic" : "none",
          scope: undefined,
        },
      });
      expect(
        mocks.commit.mock.calls[0]![0].commitServerIdentityConfigurationForm
          .clientConfiguration.clientSecret,
      ).toBe(appType === "web" ? "example-secret" : undefined);
      await waitFor(() => expect(result.current.state.step).toBe("test"));
      expect(result.current.state.values.clientSecret).toBe("");
      expect(mocks.probe).not.toHaveBeenCalled();
    },
  );
});

it("restores a saved Native Okta client without a scope override or reading a secret", async () => {
  mocks.remote.mockResolvedValue({
    id: "upstream",
    url: "https://example.okta.com/mcp",
  });
  mocks.associations.mockResolvedValue({
    associations: [
      {
        issuerUrl: "https://example.okta.com",
        remoteSessionClientId: "client",
        serverCount: 1,
      },
    ],
  });
  mocks.client.mockResolvedValue({
    id: "client",
    clientId: "example-client",
    tokenEndpointAuthMethod: "none",
    scope: [],
    callbackUrl: "https://platform.example/callback",
  });
  const { result } = mount(
    "okta",
    { values: { ...initialState("okta").values, oktaOrg: "example.okta.com" } },
    { url: "https://example.okta.com/mcp", instanceUrl: "" },
  );
  await waitFor(() => expect(result.current.state.saved).toBe(true));
  expect(result.current.state.values).toMatchObject({
    oktaAppType: "native",
    clientSecret: "",
  });
  expect(result.current.state.authorized).toBe(false);
  expect(mocks.commit).not.toHaveBeenCalled();
});

it.each(["https://example.okta.com/mcp", accountSetupUrls.okta])(
  "retries failed Okta credential saving from %s without duplicate source writes",
  async (originalUrl) => {
    mocks.remote.mockResolvedValue({
      id: "upstream",
      url: originalUrl,
    });
    mocks.provider.mockRejectedValue({ statusCode: 404 });
    mocks.commit
      .mockRejectedValueOnce(new Error("temporary"))
      .mockResolvedValue({ status: "registered" });
    const { result } = mount(
      "okta",
      {
        step: "credentials",
        values: {
          ...initialState("okta").values,
          oktaOrg: "other.okta.com",
          clientId: "example-client",
          clientSecret: "example-secret",
        },
      },
      { url: originalUrl, instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toBeTruthy());
    expect(result.current.state.saved).toBe(false);
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(mocks.updateRemote).toHaveBeenCalledTimes(1);
    expect(mocks.updateRemote).toHaveBeenCalledWith({
      updateServerForm: { id: "upstream", url: "https://other.okta.com/mcp" },
    });
    expect(mocks.commit).toHaveBeenCalledTimes(2);
    expect(mocks.probe).not.toHaveBeenCalled();
  },
);

it.each(["web", "native"])(
  "verifies Okta %s sign-in separately from the authenticated connection test (mocked API)",
  async (appType) => {
    mocks.remote.mockResolvedValue({
      id: "upstream",
      url: "https://example.okta.com/mcp",
    });
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://example.okta.com",
          remoteSessionClientId: "client",
          serverCount: 1,
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "client",
      clientId: "example-client",
      tokenEndpointAuthMethod:
        appType === "web" ? "client_secret_basic" : "none",
      scope: ["okta.users.read"],
      callbackUrl: "https://platform.example/callback",
    });
    vi.mocked(window.open).mockReturnValue({
      closed: true,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    } as unknown as Window);
    const { result } = mount(
      "okta",
      {
        step: "test",
        values: {
          ...initialState("okta").values,
          oktaOrg: "example.okta.com",
          oktaAppType: appType,
        },
      },
      { url: "https://example.okta.com/mcp", instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.signIn());
    act(() => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(result.current.state.authorized).toBe(true));
    expect(result.current.state.tested).toBe(false);
    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.state.tested).toBe(true));
    expect(result.current.toolCount).toBe(2);
    expect(mocks.probe).toHaveBeenCalledTimes(2);
    expect(mocks.probe.mock.calls[1]![1]).toMatchObject({
      testServerConnectionRequestBody: { mcpServerId: server.id },
    });
  },
);

describe("Greenhouse automatic registration", () => {
  it("hydrates the automatic client with the discovered issuer and scope", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://auth.greenhouse.io",
          remoteSessionClientId: "greenhouse-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: true,
          remoteSessionClientId: "greenhouse-client",
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "greenhouse-client",
      clientId: "registered-client",
      tokenEndpointAuthMethod: "none",
      scope: ["greenhouse:mcp_client"],
      callbackUrl: "https://platform.example/callback",
    });
    const { result } = mount("greenhouse", { step: "client" });

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.step).toBe("test"));
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("recovers an incomplete install after its disabled credential is turned on", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://auth.greenhouse.io",
          remoteSessionClientId: "greenhouse-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: false,
          remoteSessionClientId: "greenhouse-client",
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "greenhouse-client",
      clientId: "registered-client",
      tokenEndpointAuthMethod: "none",
      scope: ["greenhouse:mcp_client"],
      callbackUrl: "https://platform.example/callback",
    });
    const incomplete = mount("greenhouse", { step: "client" });

    await waitFor(() => expect(incomplete.result.current.loading).toBe(false));
    expect(incomplete.result.current.state.saved).toBe(false);
    act(() => incomplete.result.current.next());
    await waitFor(() =>
      expect(incomplete.result.current.recovery).toBe("settings"),
    );
    expect(incomplete.result.current.state.step).toBe("client");
    expect(mocks.commit).not.toHaveBeenCalled();

    incomplete.unmount();
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: true,
          remoteSessionClientId: "greenhouse-client",
        },
      ],
    });
    const resumed = mount("greenhouse", { step: "client" });

    await waitFor(() => expect(resumed.result.current.state.saved).toBe(true));
    act(() => resumed.result.current.next());
    await waitFor(() => expect(resumed.result.current.state.step).toBe("test"));
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("explains how to recover when automatic setup did not create a credential", async () => {
    const { result } = mount("greenhouse", { step: "client" });

    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());

    await waitFor(() =>
      expect(result.current.error).toMatch(/add a credential/i),
    );
    expect(result.current.state.step).toBe("client");
    expect(result.current.recovery).toBe("settings");
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("reports an availability check failure and allows retry", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://auth.greenhouse.io",
          remoteSessionClientId: "greenhouse-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: true,
          remoteSessionClientId: "greenhouse-client",
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "greenhouse-client",
      clientId: "registered-client",
      tokenEndpointAuthMethod: "none",
      scope: ["greenhouse:mcp_client"],
    });
    const { result } = mount("greenhouse", { step: "client" });

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    mocks.server.mockRejectedValueOnce(new Error("Network unavailable"));
    act(() => result.current.next());

    await waitFor(() => expect(result.current.error).toMatch(/try again/i));
    expect(result.current.state.step).toBe("client");

    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.step).toBe("test"));
  });
});

describe("Airtable DCR recovery", () => {
  function setCredential({
    enabled = true,
    cimd = false,
  }: { enabled?: boolean; cimd?: boolean } = {}) {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://airtable.com/oauth2/v1",
          remoteSessionClientId: "airtable-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [{ enabled, remoteSessionClientId: "airtable-client" }],
    });
    mocks.client.mockResolvedValue({
      id: "airtable-client",
      clientId: cimd
        ? "https://platform.example/cimd/airtable"
        : "registered-airtable-client",
      clientIdMetadataUri: cimd
        ? "https://platform.example/cimd/airtable"
        : undefined,
      tokenEndpointAuthMethod: "none",
      scope: [],
      callbackUrl: "https://platform.example/callback",
    });
  }

  it("rechecks Settings and reuses an enabled DCR credential without registering again", async () => {
    const { result, rerender } = mount("airtable", { step: "access" });
    await waitFor(() => expect(result.current.loading).toBe(false));

    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("settings"));
    expect(result.current.state.step).toBe("access");

    setCredential();
    rerender({
      mcpServer: { ...server, updatedAt: new Date("2026-12-12T06:00:00Z") },
    });
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.savedClientId).toBe("registered-airtable-client");

    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.step).toBe("test"));
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("rejects an existing CIMD credential instead of showing its URL as the allowlist ID", async () => {
    setCredential({ cimd: true });
    const { result } = mount("airtable", { step: "access" });
    await waitFor(() => expect(result.current.loading).toBe(false));

    expect(result.current.state.saved).toBe(false);
    expect(result.current.savedClientId).toBeUndefined();
    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("settings"));
    expect(result.current.error).toMatch(/uses a Client ID Metadata Document/);
    expect(result.current.error).toMatch(/Dynamic Client Registration/);
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("uses the replacement DCR credential after the older CIMD credential is turned off", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://airtable.com/oauth2/v1",
          remoteSessionClientId: "older-cimd",
          serverCount: 1,
        },
        {
          issuerUrl: "https://airtable.com/oauth2/v1",
          remoteSessionClientId: "replacement-dcr",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [
        { enabled: true, remoteSessionClientId: "older-cimd" },
        { enabled: true, remoteSessionClientId: "replacement-dcr" },
      ],
    });
    mocks.client.mockImplementation(async ({ id }: { id: string }) =>
      id === "older-cimd"
        ? {
            id,
            clientId: "https://platform.example/cimd/airtable",
            clientIdMetadataUri: "https://platform.example/cimd/airtable",
            tokenEndpointAuthMethod: "none",
            scope: [],
            callbackUrl: "https://platform.example/callback",
          }
        : {
            id,
            clientId: "registered-airtable-client",
            tokenEndpointAuthMethod: "none",
            scope: [],
            callbackUrl: "https://platform.example/callback",
          },
    );
    const { result } = mount("airtable", { step: "access" });
    await waitFor(() => expect(result.current.loading).toBe(false));

    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("settings"));
    expect(result.current.error).toMatch(/turn off this CIMD credential/i);

    mocks.authentication.mockResolvedValue({
      clients: [
        { enabled: false, remoteSessionClientId: "older-cimd" },
        { enabled: true, remoteSessionClientId: "replacement-dcr" },
      ],
    });
    act(() => result.current.retryLoad());

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.savedClientId).toBe("registered-airtable-client");
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("requires an admin to enable the server before offering sign-in", async () => {
    setCredential();
    mocks.server.mockResolvedValue({ ...server, visibility: "disabled" });
    const { result } = mount("airtable", { step: "access" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));

    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("availability"));
    expect(result.current.error).toMatch(/set Availability to Enabled/);
    expect(result.current.state.step).toBe("access");
    expect(mocks.commit).not.toHaveBeenCalled();
  });
});

describe("Pigment automatic registration", () => {
  it("restores the live workspace when DCR reuses an existing client", async () => {
    const original = "https://pigment.app/api/mcp/public/original";
    const replacement = "https://pigment.app/api/mcp/public/replacement";
    const issuer = "https://auth.pigment.app";
    mocks.remote.mockResolvedValue({ id: "upstream", url: original });
    mocks.discoverProtectedResource.mockResolvedValue({
      available: true,
      metadata: { authorizationServers: [issuer] },
    });
    mocks.provider.mockResolvedValue({
      id: "pigment-provider",
      issuer,
      authorizationEndpoint: `${issuer}/authorize`,
      tokenEndpoint: `${issuer}/token`,
      registrationEndpoint: `${issuer}/register`,
      tokenEndpointAuthMethodsSupported: ["none"],
    });
    mocks.commit.mockResolvedValue({ status: "linked" });
    const initial = initialState("pigment");
    const { result } = mount(
      "pigment",
      {
        step: "client",
        values: {
          ...initial.values,
          pigmentWorkspaceUrl: replacement,
          pigmentCallbackUrl: "https://platform.example/callback",
          pigmentCallbackAllowed: "confirmed",
        },
        configChanged: true,
      },
      { url: original, instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.loading).toBe(false));
    await waitFor(() =>
      expect(result.current.state.sourceFingerprint).toBeTruthy(),
    );

    act(() => result.current.next());
    await waitFor(() => expect(result.current.error).toMatch(/Couldn’t save/));

    expect(mocks.updateRemote).toHaveBeenNthCalledWith(1, {
      updateServerForm: { id: "upstream", url: replacement },
    });
    expect(mocks.updateRemote).toHaveBeenNthCalledWith(2, {
      updateServerForm: { id: "upstream", url: original },
    });
    expect(result.current.state.step).toBe("client");
    expect(result.current.state.saved).toBe(false);
  });

  it("finishes registration when background issuer discovery resolves during the save", async () => {
    const workspace = "https://pigment.app/api/mcp/public/workspace-id";
    const issuer = "https://auth.pigment.app";
    let finishBackground!: (value: unknown) => void;
    const background = new Promise((resolve) => {
      finishBackground = resolve;
    });
    mocks.remote.mockResolvedValue({ id: "upstream", url: workspace });
    mocks.discoverProtectedResource
      .mockImplementationOnce(() => background)
      .mockResolvedValue({
        available: true,
        metadata: { authorizationServers: [issuer] },
      });
    mocks.provider.mockResolvedValue({
      id: "pigment-provider",
      issuer,
      authorizationEndpoint: `${issuer}/authorize`,
      tokenEndpoint: `${issuer}/token`,
      registrationEndpoint: `${issuer}/register`,
      tokenEndpointAuthMethodsSupported: ["none"],
    });
    let finishCommit!: (value: { status: string }) => void;
    mocks.commit.mockImplementation(
      () =>
        new Promise((resolve) => {
          finishCommit = resolve;
        }),
    );
    const configured = vi.fn().mockResolvedValue(undefined);
    const initial = initialState("pigment");
    const { result } = mount(
      "pigment",
      {
        step: "client",
        values: {
          ...initial.values,
          pigmentWorkspaceUrl: workspace,
          pigmentCallbackUrl: "https://platform.example/callback",
          pigmentCallbackAllowed: "confirmed",
        },
      },
      { url: workspace, instanceUrl: "" },
      configured,
    );

    await waitFor(() =>
      expect(mocks.discoverProtectedResource).toHaveBeenCalledTimes(1),
    );
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(mocks.commit).toHaveBeenCalled());
    await act(async () =>
      finishBackground({
        available: true,
        metadata: { authorizationServers: [issuer] },
      }),
    );
    await act(async () => finishCommit({ status: "registered" }));

    await waitFor(() => expect(configured).toHaveBeenCalled());
    expect(result.current.error).toBeNull();
  });

  it("retries read-only issuer discovery when reopening setup", async () => {
    const workspace = "https://pigment.app/api/mcp/public/workspace-id";
    const issuer = "https://auth.pigment.app";
    mocks.remote.mockResolvedValue({ id: "upstream", url: workspace });
    mocks.discoverProtectedResource
      .mockResolvedValueOnce({ available: false })
      .mockResolvedValue({
        available: true,
        metadata: { authorizationServers: [issuer] },
      });
    mocks.provider.mockResolvedValue({
      id: "pigment-provider",
      issuer,
      authorizationEndpoint: `${issuer}/authorize`,
      tokenEndpoint: `${issuer}/token`,
    });
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: issuer,
          remoteSessionClientId: "pigment-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [{ enabled: true, remoteSessionClientId: "pigment-client" }],
    });
    mocks.client.mockResolvedValue({
      id: "pigment-client",
      clientId: "registered-pigment-client",
      remoteSessionIssuerId: "pigment-provider",
      tokenEndpointAuthMethod: "none",
      scope: [],
      callbackUrl: "https://platform.example/callback",
    });
    const initial = initialState("pigment");
    const { result } = mount(
      "pigment",
      {
        step: "test",
        values: {
          ...initial.values,
          pigmentWorkspaceUrl: workspace,
          pigmentCallbackUrl: "https://platform.example/callback",
          pigmentCallbackAllowed: "confirmed",
        },
      },
      { url: workspace, instanceUrl: "" },
    );

    await waitFor(() =>
      expect(result.current.error).toMatch(/discover Pigment/),
    );
    act(() => result.current.retryLoad());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.error).toBeNull();
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("renders before a workspace URL is entered", async () => {
    const { result } = mount("pigment", { step: "workspace" });

    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBeNull();
    expect(result.current.state.values.pigmentWorkspaceUrl).toBe("");
  });

  it("saves the generated endpoint and finds the DCR credential", async () => {
    const pending = "https://pigment.app/speakeasy-mcp-setup";
    const workspace = "https://pigment.app/api/mcp/public/workspace-id";
    const source = { url: pending, instanceUrl: "" };
    mocks.remote.mockResolvedValue({ id: "upstream", url: pending });
    mocks.discoverProtectedResource.mockResolvedValue({
      available: true,
      metadata: { authorizationServers: ["https://auth.pigment.app"] },
    });
    mocks.provider.mockRejectedValue(
      Object.assign(new Error("not found"), { statusCode: 404 }),
    );
    mocks.fetchProviderMetadata.mockResolvedValue({
      issuer: "https://auth.pigment.app",
      authorizationEndpoint: "https://auth.pigment.app/authorize",
      tokenEndpoint: "https://auth.pigment.app/token",
      registrationEndpoint: "https://auth.pigment.app/register",
      tokenEndpointAuthMethodsSupported: ["none"],
      responseTypesSupported: ["code"],
      codeChallengeMethodsSupported: ["S256"],
      grantTypesSupported: ["authorization_code", "refresh_token"],
    });
    mocks.commit.mockImplementation(async () => {
      mocks.associations.mockResolvedValue({
        associations: [
          {
            issuerUrl: "https://auth.pigment.app",
            remoteSessionClientId: "pigment-client",
            serverCount: 1,
          },
        ],
      });
      mocks.authentication.mockResolvedValue({
        clients: [{ enabled: true, remoteSessionClientId: "pigment-client" }],
      });
      mocks.client.mockResolvedValue({
        id: "pigment-client",
        clientId: "registered-pigment-client",
        remoteSessionIssuerId: "pigment-provider",
        tokenEndpointAuthMethod: "none",
        scope: [],
        callbackUrl: "https://platform.example/callback",
      });
      mocks.provider.mockResolvedValue({
        id: "pigment-provider",
        issuer: "https://auth.pigment.app",
      });
      return { status: "registered" };
    });
    const popup = {
      closed: true,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const state = initialState("pigment");
    const { result } = mount(
      "pigment",
      {
        step: "client",
        values: {
          ...state.values,
          pigmentWorkspaceUrl: workspace,
          pigmentCallbackAllowed: "confirmed",
        },
        configChanged: true,
      },
      source,
    );
    await waitFor(() => expect(result.current.loading).toBe(false));
    await waitFor(() =>
      expect(result.current.state.sourceFingerprint).toBeTruthy(),
    );
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.error).toBeNull();
    expect(result.current.state.step).toBe("test");

    expect(mocks.updateRemote).toHaveBeenCalledWith({
      updateServerForm: { id: "upstream", url: workspace },
    });
    expect(mocks.commit).toHaveBeenCalledWith({
      commitServerIdentityConfigurationForm: expect.objectContaining({
        clientMode: "auto",
        registrationMethod: "dcr",
        createProvider: expect.objectContaining({
          issuer: "https://auth.pigment.app",
          authorizationEndpoint: "https://auth.pigment.app/authorize",
          tokenEndpoint: "https://auth.pigment.app/token",
          registrationEndpoint: "https://auth.pigment.app/register",
        }),
        clientConfiguration: expect.objectContaining({
          clientId: undefined,
          clientSecret: undefined,
          tokenEndpointAuthMethod: "none",
        }),
      }),
    });
    act(() => result.current.signIn());
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
    });
    await waitFor(() => expect(result.current.state.authorized).toBe(true));

    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.state.tested).toBe(true));
    expect(result.current.toolCount).toBe(2);
    expect(mocks.probe).toHaveBeenCalled();
  });

  it.each(["existing", "new"] as const)(
    "rejects %s Pigment OAuth metadata without a DCR endpoint",
    async (kind) => {
      const pending = "https://pigment.app/speakeasy-mcp-setup";
      const workspace = "https://pigment.app/api/mcp/public/workspace-id";
      const source = { url: pending, instanceUrl: "" };
      mocks.remote.mockResolvedValue({ id: "upstream", url: pending });
      mocks.discoverProtectedResource.mockResolvedValue({
        available: true,
        metadata: { authorizationServers: ["https://auth.pigment.app"] },
      });
      const metadata = {
        id: "pigment-provider",
        issuer: "https://auth.pigment.app",
        authorizationEndpoint: "https://auth.pigment.app/authorize",
        tokenEndpoint: "https://auth.pigment.app/token",
        tokenEndpointAuthMethodsSupported: ["none"],
      };
      if (kind === "existing") mocks.provider.mockResolvedValue(metadata);
      else {
        mocks.provider.mockRejectedValue(
          Object.assign(new Error("not found"), { statusCode: 404 }),
        );
        mocks.fetchProviderMetadata.mockResolvedValue(metadata);
      }
      const initial = initialState("pigment");
      const { result } = mount(
        "pigment",
        {
          step: "client",
          values: {
            ...initial.values,
            pigmentWorkspaceUrl: workspace,
            pigmentCallbackAllowed: "confirmed",
          },
          configChanged: true,
        },
        source,
      );
      await waitFor(() => expect(result.current.loading).toBe(false));
      await waitFor(() =>
        expect(result.current.state.sourceFingerprint).toBeTruthy(),
      );

      act(() => result.current.next());
      await waitFor(() =>
        expect(result.current.error).toMatch(/Couldn’t save/),
      );

      expect(mocks.commit).not.toHaveBeenCalled();
      expect(result.current.state.saved).toBe(false);
    },
  );
});

describe("Pendo regional automatic registration", () => {
  const source = {
    url: "https://app.pendo.io/mcp/v0/shttp",
    instanceUrl: "",
  };

  function pendingEuState(): Partial<State> {
    const state = initialState("pendo");
    return {
      step: "access",
      values: { ...state.values, pendoRegion: "eu" },
      configChanged: true,
    };
  }

  it("saves the selected region before requiring its destination credential", async () => {
    mocks.remote.mockResolvedValue({ id: "upstream", url: source.url });
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://app.pendo.io",
          remoteSessionClientId: "pendo-us-cimd",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [{ enabled: true, remoteSessionClientId: "pendo-us-cimd" }],
    });
    mocks.client.mockResolvedValue({
      id: "pendo-us-cimd",
      clientId: "https://platform.example/cimd/pendo",
      clientIdMetadataUri: "https://platform.example/cimd/pendo",
      remoteSessionIssuerId: "pendo-us-issuer",
      tokenEndpointAuthMethod: "none",
      scope: [],
    });
    mocks.provider.mockResolvedValue({
      id: "pendo-us-issuer",
      issuer: "https://app.pendo.io",
    });

    const { result } = mount("pendo", pendingEuState(), source);
    await waitFor(() => expect(result.current.loading).toBe(false));
    await waitFor(() =>
      expect(result.current.state.sourceFingerprint).toBeTruthy(),
    );
    act(() => result.current.next());
    await waitFor(() => expect(mocks.updateRemote).toHaveBeenCalledOnce());

    expect(mocks.updateRemote).toHaveBeenCalledWith({
      updateServerForm: {
        id: "upstream",
        url: "https://app.eu.pendo.io/mcp/v0/shttp",
      },
    });
    await waitFor(() => expect(result.current.recovery).toBe("settings"));
    expect(result.current.error).toMatch(/credential whose issuer matches/);
    expect(result.current.state.step).toBe("access");
  });

  it("keeps the pending region through credential hydration and reload until saving", async () => {
    const key = "pendo-pending-region-hydration";
    mocks.remote.mockResolvedValue({ id: "upstream", url: source.url });
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://app.eu.pendo.io",
          remoteSessionClientId: "pendo-cimd",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [{ enabled: true, remoteSessionClientId: "pendo-cimd" }],
    });
    mocks.client.mockResolvedValue({
      id: "pendo-cimd",
      clientId: "https://platform.example/cimd/pendo",
      clientIdMetadataUri: "https://platform.example/cimd/pendo",
      tokenEndpointAuthMethod: "none",
      scope: [],
    });
    const first = mount("pendo", pendingEuState(), source);

    await waitFor(() => expect(first.result.current.state.saved).toBe(true));
    await waitFor(() =>
      expect(first.result.current.state.sourceFingerprint).toBeTruthy(),
    );
    expect(first.result.current.state.configChanged).toBe(true);
    saveProviderProgress(key, first.result.current.state);
    const fingerprint = first.result.current.state.sourceFingerprint;
    first.unmount();

    const reopened = mount(
      "pendo",
      loadProviderProgress("pendo", key, { pendoRegion: "us" }, fingerprint),
      source,
    );
    await waitFor(() => expect(reopened.result.current.state.saved).toBe(true));
    expect(reopened.result.current.state.values.pendoRegion).toBe("eu");
    expect(reopened.result.current.state.configChanged).toBe(true);

    act(() => reopened.result.current.next());
    await waitFor(() =>
      expect(reopened.result.current.state.step).toBe("test"),
    );
    expect(mocks.updateRemote).toHaveBeenCalledExactlyOnceWith({
      updateServerForm: {
        id: "upstream",
        url: "https://app.eu.pendo.io/mcp/v0/shttp",
      },
    });
    expect(mocks.commit).not.toHaveBeenCalled();
    expect(mocks.probe).not.toHaveBeenCalled();
    sessionStorage.removeItem(key);
  });
});

describe("Omni automatic registration", () => {
  it.each([
    ["DCR", {}],
    [
      "CIMD",
      {
        clientId: "https://platform.example/cimd/omni",
        clientIdMetadataUri: "https://platform.example/cimd/omni",
      },
    ],
  ] as const)(
    "hydrates the discovered %s credential and advances to testing",
    async (_method, clientOverrides) => {
      mocks.associations.mockResolvedValue({
        associations: [
          {
            issuerUrl: "https://callbacks.omniapp.co",
            remoteSessionClientId: "omni-client",
            serverCount: 1,
          },
        ],
      });
      mocks.authentication.mockResolvedValue({
        clients: [{ enabled: true, remoteSessionClientId: "omni-client" }],
      });
      mocks.client.mockResolvedValue({
        id: "omni-client",
        clientId: "registered-client",
        tokenEndpointAuthMethod: "none",
        scope: ["mcp:access"],
        ...clientOverrides,
      });

      const { result } = mount("omni", { step: "access" });
      await waitFor(() => expect(result.current.state.saved).toBe(true));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.state.step).toBe("test"));

      expect(mocks.commit).not.toHaveBeenCalled();
    },
  );
});

describe("HackerRank automatic registration", () => {
  function setCredential() {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://www.hackerrank.com/work/oauth/mcp",
          remoteSessionClientId: "hackerrank-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [{ enabled: true, remoteSessionClientId: "hackerrank-client" }],
    });
    mocks.client.mockResolvedValue({
      id: "hackerrank-client",
      clientId: "registered-client",
      tokenEndpointAuthMethod: "none",
      scope: ["mcp:hrw"],
    });
  }

  it("requires an admin to enable the server before offering sign-in", async () => {
    mocks.server.mockResolvedValue({ ...server, visibility: "disabled" });
    setCredential();
    const { result } = mount("hackerrank", { step: "access" });

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("availability"));

    expect(result.current.state.step).toBe("access");
    expect(result.current.error).toMatch(/set Availability to Enabled/);
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("blocks Back while checking server availability", async () => {
    let resolveAvailability!: (value: typeof server) => void;
    mocks.server.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveAvailability = resolve;
        }),
    );
    setCredential();
    const { result } = mount("hackerrank", { step: "access" });

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.pending).toBe("save"));
    act(() => result.current.dispatch({ type: "back" }));
    expect(result.current.state.step).toBe("access");

    await act(async () => resolveAvailability(server));
    await waitFor(() => expect(result.current.state.step).toBe("test"));
    expect(result.current.pending).toBeNull();
  });

  it("clears a stale availability check when the server target refreshes", async () => {
    let resolveAvailability!: (value: typeof server) => void;
    mocks.server.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveAvailability = resolve;
        }),
    );
    setCredential();
    const mounted = mount("hackerrank", { step: "access" });

    await waitFor(() => expect(mounted.result.current.state.saved).toBe(true));
    act(() => mounted.result.current.next());
    await waitFor(() => expect(mounted.result.current.pending).toBe("save"));

    mounted.rerender({
      mcpServer: { ...server, updatedAt: new Date("2026-12-16T06:00:00Z") },
    });
    await waitFor(() => expect(mounted.result.current.pending).toBeNull());
    expect(mounted.result.current.state.step).toBe("access");

    await act(async () => resolveAvailability(server));
    expect(mounted.result.current.state.step).toBe("access");
    expect(mounted.result.current.pending).toBeNull();
  });
});

describe("Clay automatic registration", () => {
  it("hydrates and reuses a matching configured credential without committing a new client", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://api.clay.com",
          remoteSessionClientId: "clay-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: true,
          remoteSessionClientId: "clay-client",
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "clay-client",
      clientId: "registered-client",
      tokenEndpointAuthMethod: "none",
      scope: ["mcp"],
      callbackUrl: "https://platform.example/callback",
    });
    const { result } = mount("clay", { step: "access" });

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.savedClientId).toBe("registered-client");
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.step).toBe("test"));

    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("requires an admin to enable the server before offering sign-in", async () => {
    const disabledServer = { ...server, visibility: "disabled" };
    mocks.server.mockResolvedValue(disabledServer);
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://api.clay.com",
          remoteSessionClientId: "clay-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [{ enabled: true, remoteSessionClientId: "clay-client" }],
    });
    mocks.client.mockResolvedValue({
      id: "clay-client",
      clientId: "registered-client",
      tokenEndpointAuthMethod: "none",
      scope: ["mcp"],
    });
    const { result } = mount("clay", { step: "access" });

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("availability"));

    expect(result.current.state.step).toBe("access");
    expect(result.current.error).toMatch(/set Availability to Enabled/);
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("does not mark a disabled matching credential ready", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://api.clay.com",
          remoteSessionClientId: "disabled-clay-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: false,
          remoteSessionClientId: "disabled-clay-client",
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "disabled-clay-client",
      clientId: "registered-client",
      tokenEndpointAuthMethod: "none",
      scope: ["mcp"],
    });
    const { result } = mount("clay", { step: "access" });

    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.state.saved).toBe(false);
    expect(result.current.savedClientId).toBeUndefined();
    expect(mocks.client).not.toHaveBeenCalled();

    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("settings"));
    expect(result.current.state.step).toBe("access");
    expect(mocks.commit).not.toHaveBeenCalled();
  });

  it("blocks missing automatic registration instead of creating a manual client", async () => {
    const { result } = mount("clay", { step: "access" });
    await waitFor(() => expect(result.current.loading).toBe(false));

    act(() => result.current.next());
    await waitFor(() =>
      expect(result.current.error).toBe(
        "Clay automatic registration is not ready. Open identity settings and turn on the matching Clay credential, or add one with Dynamic Client Registration (DCR), then return to Setup.",
      ),
    );

    expect(result.current.state.step).toBe("access");
    expect(result.current.recovery).toBe("settings");
    expect(mocks.commit).not.toHaveBeenCalled();
  });
});

describe("BambooHR OAuth contract", () => {
  it("restores entity scopes from a saved client in a fresh session", async () => {
    mocks.remote.mockResolvedValue({
      id: "upstream",
      url: "https://example.bamboohr.com/api/mcp",
    });
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://example.bamboohr.com",
          remoteSessionClientId: "client",
          serverCount: 1,
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "client",
      clientId: "bamboo-client",
      tokenEndpointAuthMethod: "client_secret_post",
      scope: ["mcp", "offline_access", "time_off"],
      callbackUrl: "https://platform.example/callback",
    });
    const state = initialState("bamboohr");
    const { result } = mount(
      "bamboohr",
      {
        values: { ...state.values, bambooHRSubdomain: "example" },
      },
      { url: "https://example.bamboohr.com/api/mcp", instanceUrl: "" },
    );

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.state.values.bambooHREntityScopes).toBe("time_off");
    expect(result.current.state.configChanged).toBe(false);

    act(() => {
      result.current.changeField({
        field: "clientId",
        value: "replacement-client",
      });
      result.current.changeField({
        field: "clientSecret",
        value: "replacement-secret",
      });
      result.current.dispatch({ type: "goto", step: "credentials" });
    });
    await waitFor(() =>
      expect(result.current.state).toMatchObject({
        step: "credentials",
        configChanged: true,
        saved: false,
      }),
    );
    act(() => result.current.next());
    await waitFor(() => expect(mocks.commit).toHaveBeenCalled());
    expect(
      mocks.commit.mock.calls[0]![0].commitServerIdentityConfigurationForm
        .clientConfiguration.scope,
    ).toEqual(["mcp", "offline_access", "time_off"]);
  });

  it("keeps a pending entity-scope edit instead of restoring saved scopes", async () => {
    mocks.remote.mockResolvedValue({
      id: "upstream",
      url: "https://example.bamboohr.com/api/mcp",
    });
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://example.bamboohr.com",
          remoteSessionClientId: "client",
          serverCount: 1,
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "client",
      scope: ["mcp", "offline_access", "time_off"],
      callbackUrl: "https://platform.example/callback",
    });
    const state = initialState("bamboohr");
    const { result } = mount(
      "bamboohr",
      {
        configChanged: true,
        values: {
          ...state.values,
          bambooHRSubdomain: "example",
          bambooHREntityScopes: "employees",
        },
      },
      { url: "https://example.bamboohr.com/api/mcp", instanceUrl: "" },
    );

    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.state.values.bambooHREntityScopes).toBe("employees");
    expect(result.current.state.configChanged).toBe(true);
  });

  it("saves the manual client with the selected entity scopes", async () => {
    const temporaryUrl = "https://www.bamboohr.com/speakeasy-mcp-setup";
    mocks.provider.mockRejectedValue({ statusCode: 404 });
    mocks.remote.mockResolvedValue({ id: "upstream", url: temporaryUrl });
    const state = initialState("bamboohr");
    const { result } = mount(
      "bamboohr",
      {
        step: "credentials",
        values: {
          ...state.values,
          bambooHRSubdomain: "example",
          bambooHREntityScopes: "time_off",
          clientId: "bamboo-client",
          clientSecret: "bamboo-secret",
        },
      },
      { url: temporaryUrl, instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(mocks.commit).toHaveBeenCalled());

    expect(
      mocks.commit.mock.calls[0]![0].commitServerIdentityConfigurationForm,
    ).toMatchObject({
      targetServerOnly: true,
      clientMode: "manual",
      createProvider: {
        issuer: "https://example.bamboohr.com",
        authorizationEndpoint:
          "https://example.bamboohr.com/authorize.php?request=authorize&v=2",
        tokenEndpoint: "https://example.bamboohr.com/token.php?request=token",
      },
      clientConfiguration: {
        clientId: "bamboo-client",
        clientSecret: "bamboo-secret",
        tokenEndpointAuthMethod: "client_secret_post",
        scope: ["mcp", "offline_access", "time_off"],
      },
    });
  });

  it("blocks credential saving when entity scopes are invalid", async () => {
    const temporaryUrl = "https://www.bamboohr.com/speakeasy-mcp-setup";
    mocks.provider.mockRejectedValue({ statusCode: 404 });
    mocks.remote.mockResolvedValue({ id: "upstream", url: temporaryUrl });
    const state = initialState("bamboohr");
    const { result } = mount(
      "bamboohr",
      {
        step: "credentials",
        values: {
          ...state.values,
          bambooHRSubdomain: "example",
          bambooHREntityScopes: "scope!",
          clientId: "bamboo-client",
          clientSecret: "bamboo-secret",
        },
      },
      { url: temporaryUrl, instanceUrl: "" },
    );
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() =>
      expect(result.current.state.errors.bambooHREntityScopes).toMatch(
        /Enter at least one entity scope/,
      ),
    );

    expect(result.current.state.step).toBe("credentials");
    expect(mocks.commit).not.toHaveBeenCalled();
  });
});

describe("Lattice OAuth contract", () => {
  it("saves a public PKCE client with exact endpoints, scopes, and no secret", async () => {
    mocks.provider.mockRejectedValue({ statusCode: 404 });
    const state = initialState("lattice");
    const { result } = mount("lattice", {
      step: "credentials",
      values: { ...state.values, clientId: " lattice-client " },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));
    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));

    expect(mocks.commit).toHaveBeenCalledWith({
      commitServerIdentityConfigurationForm: expect.objectContaining({
        clientMode: "manual",
        createProvider: expect.objectContaining({
          issuer: "https://api-auth.latticehq.com",
          authorizationEndpoint: "https://api-auth.latticehq.com/oauth2/auth",
          tokenEndpoint: "https://api-auth.latticehq.com/oauth2/token",
          tokenEndpointAuthMethodsSupported: ["none"],
          codeChallengeMethodsSupported: ["S256"],
        }),
        clientConfiguration: {
          clientId: "lattice-client",
          clientSecret: undefined,
          tokenEndpointAuthMethod: "none",
          scope: latticeScopes,
        },
      }),
    });
  });
});

describe("NetSuite OAuth contract", () => {
  const url =
    "https://td12345678-sb.suitetalk.api.netsuite.com/services/mcp/v1/suiteapp/com.netsuite.mcpstandardtools";

  function savedNetSuiteClient(
    scope: string[],
    authMethod: string,
    updatedAt: string,
  ) {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://td12345678-sb.suitetalk.api.netsuite.com",
          remoteSessionClientId: "netsuite-client",
          serverCount: 1,
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "netsuite-client",
      clientId: "public-client",
      tokenEndpointAuthMethod: authMethod,
      scope,
      updatedAt,
      callbackUrl: "https://platform.example/callback",
    });
  }

  it.each([
    [["mcp", "extra"], "none"],
    [["mcp"], "client_secret_post"],
  ] as const)(
    "clears saved state when a refreshed client has scopes %j and auth method %s",
    async (scope, authMethod) => {
      mocks.remote.mockResolvedValue({ id: "upstream", url });
      savedNetSuiteClient(["mcp"], "none", "first");
      const state = initialState("netsuite");
      const { result } = mount(
        "netsuite",
        {
          step: "test",
          values: { ...state.values, netSuiteAccountId: "TD12345678_SB" },
        },
        { url, instanceUrl: "" },
      );
      await waitFor(() => expect(result.current.state.saved).toBe(true));

      savedNetSuiteClient([...scope], authMethod, "second");
      act(() => result.current.retryLoad());

      await waitFor(() => expect(result.current.state.saved).toBe(false));
      expect(result.current.state.configChanged).toBe(true);
    },
  );
});

describe("ThoughtSpot OAuth contract", () => {
  it("creates the fixed authorization server and saves a blank-scope basic client", async () => {
    mocks.provider.mockRejectedValue({ statusCode: 404 });
    const initial = initialState("thoughtspot");
    const { result } = mount("thoughtspot", {
      step: "credentials",
      values: {
        ...initial.values,
        clientId: "thoughtspot-client",
        clientSecret: "one-time-secret",
      },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));

    act(() => result.current.next());
    await waitFor(() => expect(result.current.state.saved).toBe(true));

    expect(mocks.commit).toHaveBeenCalledWith({
      commitServerIdentityConfigurationForm: expect.objectContaining({
        createProvider: expect.objectContaining({
          issuer: "https://agent.thoughtspot.app",
          authorizationEndpoint: "https://agent.thoughtspot.app/authorize",
          tokenEndpoint: "https://agent.thoughtspot.app/token",
          tokenEndpointAuthMethodsSupported: ["client_secret_basic"],
          responseTypesSupported: ["code"],
          grantTypesSupported: ["authorization_code", "refresh_token"],
        }),
        clientMode: "manual",
        clientConfiguration: {
          clientId: "thoughtspot-client",
          clientSecret: "one-time-secret",
          tokenEndpointAuthMethod: "client_secret_basic",
          scope: [],
        },
      }),
    });
    expect(result.current.state.step).toBe("test");
  });

  it("routes a saved client through shared sign-in and connection testing", async () => {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://agent.thoughtspot.app",
          remoteSessionClientId: "thoughtspot-client",
          serverCount: 1,
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "thoughtspot-client",
      clientId: "thoughtspot-client-id",
      scope: [],
      callbackUrl: "https://platform.example/callback",
      tokenEndpointAuthMethod: "client_secret_basic",
    });
    const popup = {
      closed: true,
      location: { href: "" },
      focus: vi.fn(),
      close: vi.fn(),
    };
    vi.mocked(window.open).mockReturnValue(popup as unknown as Window);
    const { result } = mount("thoughtspot", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));

    act(() => result.current.signIn());
    act(() => void window.dispatchEvent(new Event("focus")));
    await waitFor(() => expect(result.current.state.authorized).toBe(true));

    act(() => result.current.testConnection());
    await waitFor(() => expect(result.current.state.tested).toBe(true));
    expect(result.current.toolCount).toBe(2);
    expect(mocks.probe).toHaveBeenCalled();
  });
});
describe("GC AI automatic registration", () => {
  function setCredential(authMethod = "client_secret_basic") {
    mocks.associations.mockResolvedValue({
      associations: [
        {
          issuerUrl: "https://app.gc.ai/",
          remoteSessionClientId: "gc-ai-client",
          serverCount: 1,
        },
      ],
    });
    mocks.authentication.mockResolvedValue({
      clients: [{ enabled: true, remoteSessionClientId: "gc-ai-client" }],
    });
    mocks.client.mockResolvedValue({
      id: "gc-ai-client",
      clientId: "registered-client",
      remoteSessionIssuerId: "gc-ai-issuer",
      tokenEndpointAuthMethod: authMethod,
      scope: [],
      callbackUrl: "https://platform.example/callback",
    });
  }

  it.each(["client_secret_basic", "client_secret_post"])(
    "preserves the issuer slash and reuses a confidential %s DCR credential",
    async (authMethod) => {
      setCredential(authMethod);
      const { result } = mount("gc-ai", { step: "access" });

      await waitFor(() => expect(result.current.state.saved).toBe(true));
      act(() => result.current.next());
      await waitFor(() => expect(result.current.state.step).toBe("test"));

      expect(mocks.commit).not.toHaveBeenCalled();
    },
  );

  it("recognizes an enabled personal offer without a legacy association", async () => {
    mocks.associations.mockResolvedValue({ associations: [] });
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: true,
          remoteSessionClientId: "gc-ai-client",
          servers: [{ id: server.id }],
        },
      ],
    });
    mocks.client.mockResolvedValue({
      id: "gc-ai-client",
      clientId: "registered-client",
      remoteSessionIssuerId: "gc-ai-issuer",
      tokenEndpointAuthMethod: "client_secret_basic",
      scope: [],
    });
    mocks.provider.mockResolvedValue({
      id: "gc-ai-issuer",
      issuer: "https://app.gc.ai/",
    });

    const { result } = mount("gc-ai", { step: "access" });

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(mocks.provider).toHaveBeenCalledWith({ id: "gc-ai-issuer" });
  });

  it("refreshes an offer-only credential without changing its ID", async () => {
    let authMethod = "client_secret_basic";
    mocks.associations.mockResolvedValue({ associations: [] });
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: true,
          remoteSessionClientId: "gc-ai-client",
          servers: [{ id: server.id }],
        },
      ],
    });
    mocks.client.mockImplementation(async () => ({
      id: "gc-ai-client",
      clientId: "registered-client",
      remoteSessionIssuerId: "gc-ai-issuer",
      tokenEndpointAuthMethod: authMethod,
      scope: [],
    }));
    mocks.provider.mockResolvedValue({
      id: "gc-ai-issuer",
      issuer: "https://app.gc.ai/",
    });
    const { result } = mount("gc-ai", { step: "test" });
    await waitFor(() => expect(result.current.state.saved).toBe(true));

    authMethod = "none";
    act(() => result.current.retryLoad());

    await waitFor(() => expect(result.current.state.saved).toBe(false));
    expect(result.current.state.configChanged).toBe(true);
  });

  it("selects a confidential offer when an older public offer is enabled", async () => {
    mocks.associations.mockResolvedValue({ associations: [] });
    mocks.authentication.mockResolvedValue({
      clients: [
        {
          enabled: true,
          remoteSessionClientId: "public-client",
          servers: [{ id: server.id }],
        },
        {
          enabled: true,
          remoteSessionClientId: "confidential-client",
          servers: [{ id: server.id }],
        },
      ],
    });
    mocks.client.mockImplementation(async ({ id }: { id: string }) => ({
      id,
      clientId: `${id}-id`,
      remoteSessionIssuerId: `${id}-issuer`,
      tokenEndpointAuthMethod:
        id === "public-client" ? "none" : "client_secret_post",
      scope: [],
    }));
    mocks.provider.mockImplementation(async ({ id }: { id: string }) => ({
      id,
      issuer: "https://app.gc.ai/",
    }));

    const { result } = mount("gc-ai", { step: "access" });

    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.savedClientId).toBe("confidential-client-id");
  });

  it("recomputes confidential compatibility after credential refreshes", async () => {
    setCredential("client_secret_basic");
    const { result } = mount("gc-ai", {
      step: "test",
      authorized: true,
      tested: true,
    });
    await waitFor(() => expect(result.current.state.saved).toBe(true));

    setCredential("none");
    act(() => result.current.retryLoad());
    await waitFor(() => expect(result.current.state.saved).toBe(false));
    expect(result.current.state.authorized).toBe(false);
    expect(result.current.state.tested).toBe(false);
    expect(result.current.state.configChanged).toBe(true);

    setCredential("client_secret_post");
    act(() => result.current.retryLoad());
    await waitFor(() => expect(result.current.state.saved).toBe(true));
    expect(result.current.state.configChanged).toBe(false);
  });

  it("rejects a non-confidential credential and offers DCR recovery", async () => {
    setCredential("none");
    const { result } = mount("gc-ai", { step: "access" });

    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.state.saved).toBe(false);
    act(() => result.current.next());
    await waitFor(() => expect(result.current.recovery).toBe("settings"));

    expect(result.current.error).toMatch(
      /confidential Dynamic Client Registration/,
    );
    expect(mocks.commit).not.toHaveBeenCalled();
  });
});
