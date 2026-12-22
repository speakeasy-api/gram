import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import type { ServerClientAssociation } from "@gram/client/models/components/serverclientassociation.js";
import { CreateRemoteSessionClientFormTokenEndpointAuthMethod as AuthMethod } from "@gram/client/models/components/createremotesessionclientform.js";
import { UpdateRemoteSessionClientFormTokenEndpointAuthAudienceFormat as AuthAudienceFormat } from "@gram/client/models/components/updateremotesessionclientform.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import type { ComponentProps } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ModifyAuthorizationServerSheet } from "./ModifyAuthorizationServerSheet";

const sdk = vi.hoisted(() => ({
  updateIssuer: vi.fn(async () => ({})),
  updateClient: vi.fn(async () => ({})),
  refreshMetadata: vi.fn(async () => ({})),
  fetchMetadata: vi.fn(async () => {
    throw new Error("no metadata");
  }),
  invalidateClient: vi.fn(async () => undefined),
  servers: vi.fn(() => ({
    isFetching: false,
    data: { mcpServers: [] as { id: string; name: string }[] },
  })),
  associations:
    vi.fn<
      (
        id: string,
      ) => Promise<{ associations: { remoteSessionIssuerId: string }[] }>
    >(),
}));

const rbac = vi.hoisted(() => ({
  canWrite: true,
  requested: [] as string[][],
}));
const fixture = vi.hoisted(() => ({
  legacyCallbackUrl: false,
  authMethod: "private_key_jwt",
  audienceFormat: undefined as string | undefined,
}));

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasAnyScope: (scopes: string[], resource?: string, project?: string) => {
      if (
        scopes.includes("mcp:write") &&
        resource === "server-1" &&
        project === "blocked"
      )
        return false;
      rbac.requested.push(scopes);
      return rbac.canWrite;
    },
  }),
}));
// The alert's own rendering is covered in clientAlerts.test.tsx; this stub
// only exposes what the sheet passes it.
vi.mock("@/pages/authorization-servers/clientAlerts", () => ({
  LegacyCallbackAlert: ({
    legacyCallbackUrl,
    onMigrate,
    canMigrate,
  }: {
    legacyCallbackUrl: boolean;
    onMigrate: () => void;
    canMigrate: boolean;
  }) =>
    legacyCallbackUrl ? (
      <div>
        legacy callback warning
        {canMigrate && <button onClick={onMigrate}>Migrate</button>}
      </div>
    ) : null,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({
    remoteSessionIssuers: {
      update: sdk.updateIssuer,
      refreshMetadata: sdk.refreshMetadata,
      fetchMetadata: sdk.fetchMetadata,
    },
    remoteSessionClients: { update: sdk.updateClient },
  }),
}));
vi.mock("@/components/asset-image-upload-field", () => ({
  AssetImageUploadField: () => null,
}));
vi.mock("@gram/client/react-query/mcpServers.js", () => ({
  useMcpServers: () => sdk.servers(),
  invalidateAllMcpServers: vi.fn(async () => undefined),
}));
vi.mock("@gram/client/react-query/serverClientAssociations.js", () => ({
  buildServerClientAssociationsQuery: (
    _client: unknown,
    { mcpServerId }: { mcpServerId: string },
  ) => ({
    queryKey: ["test-associations", mcpServerId],
    queryFn: () => sdk.associations(mcpServerId),
  }),
}));
vi.mock("@gram/client/react-query/remoteSessionClient.js", () => ({
  invalidateAllRemoteSessionClient: sdk.invalidateClient,
  useRemoteSessionClient: () => ({
    data: {
      id: "client-1",
      clientId: "oauth-client",
      userSessionIssuerIds: ["user-issuer-1"],
      tokenEndpointAuthMethod: fixture.authMethod,
      tokenEndpointAuthAudienceFormat: fixture.audienceFormat,
      jsonWebKeySetId: "set-1",
      legacyCallbackUrl: fixture.legacyCallbackUrl,
    },
    isLoading: false,
  }),
}));
vi.mock("./useIssuerDuplicatePreflight", () => ({
  useIssuerDuplicatePreflight: () => ({ matches: [] }),
}));
vi.mock("./IssuerDuplicateWarning", () => ({
  IssuerDuplicateWarning: () => null,
}));
vi.mock("./IssuerFormFields", () => ({
  IssuerUrlField: ({
    issuerUrl,
    onIssuerUrlChange,
  }: {
    issuerUrl: string;
    onIssuerUrlChange: (value: string) => void;
  }) => (
    <input
      aria-label="Issuer URL"
      value={issuerUrl}
      onChange={(event) => onIssuerUrlChange(event.target.value)}
    />
  ),
  EndpointsFields: () => null,
  OverridesFields: () => null,
  ClientCredentialsFields: ({
    clientSecret,
    tokenEndpointAuthMethod,
    unsupportedAuthMethod,
    onClientSecretChange,
    onTokenEndpointAuthMethodChange,
  }: {
    clientSecret: string;
    tokenEndpointAuthMethod: AuthMethod | "";
    unsupportedAuthMethod?: boolean;
    onClientSecretChange: (value: string) => void;
    onTokenEndpointAuthMethodChange: (method: AuthMethod) => void;
  }) => (
    <>
      {unsupportedAuthMethod ? (
        <span>Unsupported authentication method</span>
      ) : (
        <select
          aria-label="Authentication method"
          value={tokenEndpointAuthMethod}
          onChange={(event) =>
            onTokenEndpointAuthMethodChange(event.target.value as AuthMethod)
          }
        >
          <option value={AuthMethod.ClientSecretBasic}>
            client_secret_basic
          </option>
          <option value={AuthMethod.PrivateKeyJwt}>private_key_jwt</option>
        </select>
      )}
      {tokenEndpointAuthMethod !== AuthMethod.PrivateKeyJwt && (
        <input
          aria-label="Rotate client secret"
          value={clientSecret}
          onChange={(event) => onClientSecretChange(event.target.value)}
        />
      )}
    </>
  ),
  ClientAssertionAudienceField: ({
    value,
    onChange,
  }: {
    value: AuthAudienceFormat;
    onChange: (value: AuthAudienceFormat) => void;
  }) => (
    <select
      aria-label="Client assertion audience"
      value={value}
      onChange={(event) => onChange(event.target.value as AuthAudienceFormat)}
    >
      <option value={AuthAudienceFormat.Issuer}>Issuer URL</option>
      <option value={AuthAudienceFormat.TokenEndpoint}>
        Token endpoint URL
      </option>
    </select>
  ),
}));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  rbac.canWrite = true;
  rbac.requested = [];
  sdk.servers.mockReset();
  sdk.associations.mockReset();
  fixture.legacyCallbackUrl = false;
  fixture.authMethod = "private_key_jwt";
  fixture.audienceFormat = undefined;
});

const currentAssociation = {
  remoteSessionClientId: "client-1",
  serverCount: 1,
} as ServerClientAssociation;

it("warns when another server is associated with the same issuer", async () => {
  sdk.servers.mockReturnValue({
    isFetching: false,
    data: {
      mcpServers: [
        { id: "server-1", name: "Current server" },
        { id: "server-2", name: "Other associated server" },
      ],
    },
  });
  sdk.associations.mockResolvedValueOnce({
    associations: [{ remoteSessionIssuerId: "issuer-1" }],
  });
  const onOpenChange = vi.fn<(open: boolean) => void>();
  const trigger = document.createElement("button");
  document.body.append(trigger);
  const { unmount } = renderSheet({
    signInChoice: {
      trigger: { current: trigger },
      resourceId: "server-1",
      projectId: "project-1",
    },
    onOpenChange,
  });
  expect(
    (screen.getByRole("button", { name: "Save" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  expect(await screen.findByText("Other associated server")).toBeTruthy();
  expect(
    screen.getByText(/shared with at least 1 other MCP server/),
  ).toBeTruthy();
  expect(sdk.associations).toHaveBeenCalledExactlyOnceWith("server-2");
  expect(
    screen.getByText(/Changing URLs affects sign-in and token refresh/),
  ).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Save for all affected servers" }),
  ).toBeTruthy();
  fireEvent.click(
    screen.getByRole("button", { name: "Choose sign-in for this server only" }),
  );
  expect(onOpenChange).toHaveBeenCalledWith(false);
  unmount();
  await waitFor(() => expect(document.activeElement).toBe(trigger));
  trigger.remove();
  expect(sdk.updateIssuer).not.toHaveBeenCalled();
  expect(sdk.updateClient).not.toHaveBeenCalled();
});

it("keeps the ordinary save action for an unshared server", () => {
  renderSheet();
  expect(screen.getByRole("button", { name: "Save" })).toBeTruthy();
  expect(screen.queryByText(/shared with at least/)).toBeNull();
  expect(screen.queryByRole("button", { name: /Choose sign-in/ })).toBeNull();
});

it("keeps the warning when names are missing and no alternative is available", () => {
  renderSheet({ association: { ...currentAssociation, serverCount: 3 } });
  expect(
    screen.getByText(/shared with at least 2 other MCP servers/),
  ).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Save for all affected servers" }),
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: /Choose sign-in/ })).toBeNull();
});

it("waits on cached results and respects project write blocks", () => {
  sdk.servers.mockReturnValue({ data: { mcpServers: [] }, isFetching: true });
  renderSheet({
    signInChoice: {
      trigger: { current: null },
      resourceId: "server-1",
      projectId: "blocked",
    },
  });
  expect(screen.getByRole("button", { name: "Save" })).toHaveProperty(
    "disabled",
    true,
  );
  expect(screen.queryByRole("button", { name: /Choose sign-in/ })).toBeNull();
});

it("allows a warned save when the impact check stalls", () => {
  vi.useFakeTimers();
  try {
    sdk.servers.mockReturnValue({ data: { mcpServers: [] }, isFetching: true });
    renderSheet();
    act(() => {
      vi.advanceTimersByTime(10000);
    });
    expect(screen.getByText(/Could not check all accessible/)).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Save for all affected servers" }),
    ).toHaveProperty("disabled", false);
  } finally {
    vi.useRealTimers();
  }
});

it("does not write the shared authorization server for a secret rotation", async () => {
  fixture.authMethod = "client_secret_basic";
  sdk.servers.mockReturnValue({
    data: { mcpServers: [{ id: "other", name: "Different client" }] },
    isFetching: false,
  });
  sdk.associations.mockResolvedValueOnce({
    associations: [{ remoteSessionIssuerId: "issuer-1" }],
  });
  renderSheet();
  expect(await screen.findByText("Different client")).toBeTruthy();
  fireEvent.change(screen.getByLabelText("Rotate client secret"), {
    target: { value: "replacement" },
  });
  expect(screen.queryByText("Different client")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Save client settings" }));
  await waitFor(() => expect(sdk.updateClient).toHaveBeenCalledOnce());
  expect(sdk.updateIssuer).not.toHaveBeenCalled();
});

it("writes the client without waiting on a stalled issuer refresh", async () => {
  fixture.authMethod = "client_secret_basic";
  const queryClient = new QueryClient();
  const invalidate = vi
    .spyOn(queryClient, "invalidateQueries")
    .mockReturnValueOnce(new Promise<void>(() => {}));
  renderSheet({}, queryClient);
  fireEvent.change(screen.getByLabelText("Issuer URL"), {
    target: { value: "https://changed.example.com" },
  });
  fireEvent.change(screen.getByLabelText("Rotate client secret"), {
    target: { value: "replacement" },
  });
  await saveOnceChecked();
  await waitFor(() => expect(sdk.updateClient).toHaveBeenCalledOnce());
  await waitFor(() => expect(invalidate).toHaveBeenCalled());
  expect(sdk.refreshMetadata).toHaveBeenCalledWith({
    riskIDRequestBody: { id: "issuer-1" },
  });
  expect(sdk.updateIssuer).toHaveBeenCalledOnce();
});

it("reports a partial save and avoids writing the same URLs again on retry", async () => {
  sdk.updateClient.mockRejectedValueOnce(new Error("Client update failed"));
  renderGrantProfileSheet({ staticHeaderNames: ["X-Proxy"] });
  fireEvent.change(screen.getByLabelText("Issuer URL"), {
    target: { value: "https://changed.example.com" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Remove X-Proxy" }));
  await saveOnceChecked();
  expect(
    await screen.findByText(/Authorization Server changes were saved/),
  ).toBeTruthy();
  expect(screen.queryByDisplayValue("X-Proxy")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: /^Save/ }));
  await waitFor(() => expect(sdk.updateClient).toHaveBeenCalledTimes(2));
  expect(sdk.updateIssuer).toHaveBeenCalledOnce();
});

// A changed issuer URL is looked up before it can be saved.
async function saveOnceChecked() {
  const save = screen.getByRole("button", { name: /^Save/ });
  await waitFor(() => expect(save).toHaveProperty("disabled", false), {
    timeout: 3000,
  });
  fireEvent.click(save);
}

function renderSheet(
  props: Partial<ComponentProps<typeof ModifyAuthorizationServerSheet>> = {},
  queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  }),
) {
  return render(
    <QueryClientProvider client={queryClient}>
      <ModifyAuthorizationServerSheet
        open
        onOpenChange={vi.fn<(open: boolean) => void>()}
        association={currentAssociation}
        mcpServerId="server-1"
        {...props}
        issuer={
          {
            id: "issuer-1",
            issuer: "https://idp.example.com",
            slug: "idp",
            clientIdMetadataDocumentSupported: false,
          } as RemoteSessionIssuer
        }
      />
    </QueryClientProvider>,
  );
}

const ID_JAG_PROFILE = "urn:ietf:params:oauth:grant-profile:id-jag";

function renderGrantProfileSheet(
  issuerOverrides: Partial<RemoteSessionIssuer> = {},
) {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
      mutations: { retry: false },
    },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <ModifyAuthorizationServerSheet
        open
        onOpenChange={vi.fn<(open: boolean) => void>()}
        association={currentAssociation}
        mcpServerId="server-1"
        issuer={
          {
            id: "issuer-1",
            issuer: "https://idp.example.com",
            slug: "idp",
            authorizationEndpoint: "https://idp.example.com/authorize",
            tokenEndpoint: "https://idp.example.com/token",
            authorizationGrantProfilesSupported: [ID_JAG_PROFILE],
            clientIdMetadataDocumentSupported: false,
            projectId: "project-1",
            ...issuerOverrides,
          } as RemoteSessionIssuer
        }
      />
    </QueryClientProvider>,
  );
}

describe("ModifyAuthorizationServerSheet legacy callback migration", () => {
  it("migrates the client through the project endpoint with project:write", async () => {
    fixture.legacyCallbackUrl = true;
    renderSheet();

    fireEvent.click(screen.getByRole("button", { name: "Migrate" }));

    await waitFor(() =>
      expect(sdk.updateClient).toHaveBeenCalledWith({
        updateRemoteSessionClientForm: {
          id: "client-1",
          legacyCallbackUrl: false,
        },
      }),
    );
    expect(sdk.invalidateClient).toHaveBeenCalledOnce();
    expect(rbac.requested).toContainEqual(["project:write"]);
  });

  it("hides Migrate without project:write", () => {
    fixture.legacyCallbackUrl = true;
    rbac.canWrite = false;
    renderSheet();

    expect(screen.getByText(/legacy callback warning/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Migrate" })).toBeNull();
    expect(rbac.requested).toContainEqual(["project:write"]);
  });
});

describe("ModifyAuthorizationServerSheet", () => {
  it("blocks saving after selecting JWT when the stored audience is unsupported", () => {
    fixture.authMethod = "client_secret_post";
    fixture.audienceFormat = "future_audience";
    renderSheet();
    fireEvent.change(
      screen.getByRole("combobox", { name: "Authentication method" }),
      { target: { value: "private_key_jwt" } },
    );
    const save = screen.getByRole("button", { name: /^Save/ });
    expect(save).toHaveProperty("disabled", true);
    fireEvent.click(save);
    expect(sdk.updateIssuer).not.toHaveBeenCalled();
    expect(sdk.updateClient).not.toHaveBeenCalled();
  });

  it("preserves an unknown audience on a non-JWT save", async () => {
    fixture.authMethod = "client_secret_post";
    fixture.audienceFormat = "future_audience";
    renderSheet();
    const save = screen.getByRole("button", { name: /^Save/ });
    expect(save).toHaveProperty("disabled", false);
    fireEvent.click(save);
    await waitFor(() =>
      expect(sdk.updateClient).toHaveBeenCalledWith({
        updateRemoteSessionClientForm: expect.objectContaining({
          tokenEndpointAuthAudienceFormat: undefined,
        }),
      }),
    );
    expect(sdk.invalidateClient).toHaveBeenCalledOnce();
  });

  it.each(["method", "audience"])(
    "prevents modifying unsupported client %s",
    (kind) => {
      if (kind === "method") fixture.authMethod = "future_method";
      else fixture.audienceFormat = "future_audience";
      renderSheet();
      const save = screen.getByRole("button", { name: /^Save/ });
      expect((save as HTMLButtonElement).disabled).toBe(true);
      fireEvent.click(save);
      expect(sdk.updateIssuer).not.toHaveBeenCalled();
      expect(sdk.updateClient).not.toHaveBeenCalled();
      expect(screen.getByText(/unsupported client configuration/)).toBeTruthy();
      if (kind === "method") {
        expect(
          screen.getByText("Unsupported authentication method"),
        ).toBeTruthy();
        expect(
          screen.queryByRole("combobox", { name: "Authentication method" }),
        ).toBeNull();
      }
    },
  );

  it("keeps private_key_jwt and its audience control after an issuer URL edit", async () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <ModifyAuthorizationServerSheet
          open
          onOpenChange={vi.fn<(open: boolean) => void>()}
          association={currentAssociation}
          mcpServerId="server-1"
          issuer={
            {
              id: "issuer-1",
              issuer: "https://idp.example.com",
              slug: "idp",
              authorizationEndpoint: "https://idp.example.com/authorize",
              tokenEndpoint: "https://idp.example.com/token",
              clientIdMetadataDocumentSupported: false,
            } as RemoteSessionIssuer
          }
        />
      </QueryClientProvider>,
    );

    await waitFor(() =>
      expect(
        (
          screen.getByRole("combobox", {
            name: "Authentication method",
          }) as HTMLSelectElement
        ).value,
      ).toBe(AuthMethod.PrivateKeyJwt),
    );
    fireEvent.change(screen.getByRole("textbox", { name: "Issuer URL" }), {
      target: { value: "https://other.example.com" },
    });

    expect(
      (
        screen.getByRole("combobox", {
          name: "Authentication method",
        }) as HTMLSelectElement
      ).value,
    ).toBe(AuthMethod.PrivateKeyJwt);
    expect(
      screen.queryByRole("textbox", { name: "Rotate client secret" }),
    ).toBeNull();
    fireEvent.change(
      screen.getByRole("combobox", { name: "Client assertion audience" }),
      { target: { value: AuthAudienceFormat.TokenEndpoint } },
    );
    await saveOnceChecked();

    await waitFor(() =>
      expect(sdk.updateClient).toHaveBeenCalledWith({
        updateRemoteSessionClientForm: expect.objectContaining({
          id: "client-1",
          tokenEndpointAuthMethod: AuthMethod.PrivateKeyJwt,
          tokenEndpointAuthAudienceFormat: AuthAudienceFormat.TokenEndpoint,
          clientSecret: undefined,
        }),
      }),
    );
  });

  it("rotates project issuer headers even when no other fields change", async () => {
    renderGrantProfileSheet({ staticHeaderNames: ["X-Proxy"] });
    fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
    expect(screen.getByDisplayValue("X-Proxy")).toBeTruthy();
    const save = screen.getByRole("button", { name: /^Save/ });
    const input = screen.getByLabelText("Value for X-Proxy");
    expect(input).toHaveProperty("value", "");
    fireEvent.change(input, { target: { value: "replacement" } });
    fireEvent.click(save);
    await waitFor(() =>
      expect(sdk.updateIssuer).toHaveBeenCalledWith({
        updateIssuerRequestBody: expect.objectContaining({
          staticHeaders: { "X-Proxy": "replacement" },
          authorizationGrantProfilesSupported: undefined,
        }),
      }),
    );
  });

  it("drops pending secrets when the issuer URL changes and requires explicit clearing", async () => {
    renderGrantProfileSheet({ staticHeaderNames: ["X-Proxy"] });
    fireEvent.click(screen.getByRole("button", { name: "Advanced" }));
    fireEvent.change(screen.getByLabelText("Value for X-Proxy"), {
      target: { value: "replacement" },
    });
    fireEvent.change(screen.getByRole("textbox", { name: "Issuer URL" }), {
      target: { value: "https://other.example.com" },
    });
    expect(screen.queryByDisplayValue("replacement")).toBeNull();
    expect(
      screen.getByText(/Enter the value for “X-Proxy” again/),
    ).toBeTruthy();
    const save = screen.getByRole("button", { name: /^Save/ });
    expect(save).toHaveProperty("disabled", true);
    fireEvent.click(screen.getByRole("button", { name: "Remove X-Proxy" }));
    await saveOnceChecked();
    await waitFor(() =>
      expect(sdk.updateIssuer).toHaveBeenCalledWith({
        updateIssuerRequestBody: expect.objectContaining({
          issuer: "https://other.example.com",
          staticHeaders: {},
        }),
      }),
    );
  });

  it.each([{ projectId: "" }, { tunneledMcpServerId: "tunnel" }])(
    "hides static headers for a non-project or tunneled issuer (%o)",
    (overrides) => {
      renderGrantProfileSheet(overrides);
      expect(screen.queryByRole("button", { name: "Advanced" })).toBeNull();
    },
  );

  it("clears grant profiles when the issuer URL changes without rediscovery", async () => {
    renderGrantProfileSheet();

    fireEvent.change(screen.getByRole("textbox", { name: "Issuer URL" }), {
      target: { value: "https://other.example.com" },
    });
    await saveOnceChecked();

    await waitFor(() =>
      expect(sdk.updateIssuer).toHaveBeenCalledWith({
        updateIssuerRequestBody: expect.objectContaining({
          issuer: "https://other.example.com",
          authorizationGrantProfilesSupported: [],
        }),
      }),
    );
  });

  it("brings the saved endpoints back when the issuer URL is changed back", async () => {
    renderGrantProfileSheet();
    const url = screen.getByRole("textbox", { name: "Issuer URL" });
    fireEvent.change(url, { target: { value: "https://idp.example.co" } });
    fireEvent.change(url, { target: { value: "https://idp.example.com" } });
    const save = screen.getByRole("button", { name: /^Save/ });
    fireEvent.change(screen.getByPlaceholderText("My Authorization Server"), {
      target: { value: "Renamed" },
    });
    fireEvent.click(save);
    await waitFor(() =>
      expect(sdk.updateIssuer).toHaveBeenCalledWith({
        updateIssuerRequestBody: expect.objectContaining({
          authorizationEndpoint: "https://idp.example.com/authorize",
          tokenEndpoint: "https://idp.example.com/token",
        }),
      }),
    );
    expect(sdk.fetchMetadata).not.toHaveBeenCalled();
  });

  it("keeps saved grant profiles on an unrelated save", async () => {
    renderGrantProfileSheet();
    fireEvent.change(screen.getByPlaceholderText("My Authorization Server"), {
      target: { value: "Renamed" },
    });
    fireEvent.click(screen.getByRole("button", { name: /^Save/ }));

    await waitFor(() =>
      expect(sdk.updateIssuer).toHaveBeenCalledWith({
        updateIssuerRequestBody: expect.objectContaining({
          authorizationGrantProfilesSupported: [ID_JAG_PROFILE],
        }),
      }),
    );
    expect(sdk.refreshMetadata).not.toHaveBeenCalled();
  });

  it("preserves an omitted private_key_jwt audience format on an unrelated save", async () => {
    const queryClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <ModifyAuthorizationServerSheet
          open
          onOpenChange={vi.fn<(open: boolean) => void>()}
          association={currentAssociation}
          mcpServerId="server-1"
          issuer={
            {
              id: "issuer-1",
              issuer: "https://idp.example.com",
              slug: "idp",
              authorizationEndpoint: "https://idp.example.com/authorize",
              tokenEndpoint: "https://idp.example.com/token",
              clientIdMetadataDocumentSupported: false,
            } as RemoteSessionIssuer
          }
        />
      </QueryClientProvider>,
    );

    await waitFor(() =>
      expect(
        (
          screen.getByRole("combobox", {
            name: "Client assertion audience",
          }) as HTMLSelectElement
        ).value,
      ).toBe(AuthAudienceFormat.Issuer),
    );
    fireEvent.click(screen.getByRole("button", { name: /^Save/ }));

    await waitFor(() =>
      expect(sdk.updateClient).toHaveBeenCalledWith({
        updateRemoteSessionClientForm: expect.objectContaining({
          id: "client-1",
          tokenEndpointAuthMethod: AuthMethod.PrivateKeyJwt,
          tokenEndpointAuthAudienceFormat: undefined,
        }),
      }),
    );
  });
});
