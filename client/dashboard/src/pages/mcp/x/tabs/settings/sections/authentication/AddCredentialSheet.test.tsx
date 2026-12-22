import { TooltipProvider } from "@/components/ui/Tooltip";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AddCredentialSheet } from "./AddCredentialSheet";

const mocks = vi.hoisted(() => ({
  attach: vi.fn(),
  create: vi.fn(),
  createSignIn: vi.fn(),
  createDocumentSignIn: vi.fn(),
  deleteSignIn: vi.fn(),
  pickableIssuers: [] as unknown[],
  createOptions: null as { onError?: (error: Error) => void } | null,
  clientPages: [] as unknown[][],
  registrationsFailed: false,
  registrations: [] as unknown[],
  issuers: [] as unknown[],
  issuersLoading: false,
  issuersFailed: false,
  authorizationServers: undefined as string[] | undefined,
  extraRegistrations: [] as string[],
  credentialsState: "ok" as "ok" | "pending" | "failed",
  discover: vi.fn(),
  getIssuer: vi.fn(),
  fetchMetadata: vi.fn(),
  createIssuer: vi.fn(),
}));

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
  useProjectSlugForRequests: () => "project",
  useSdkClient: () => ({
    remoteMcp: { discoverProtectedResourceMetadata: mocks.discover },
    remoteSessionIssuers: {
      get: mocks.getIssuer,
      fetchMetadata: mocks.fetchMetadata,
      create: mocks.createIssuer,
    },
    remoteSessionClients: {
      create: mocks.createSignIn,
      createCimd: mocks.createDocumentSignIn,
      delete: mocks.deleteSignIn,
    },
    authClients: {
      list: () =>
        mocks.credentialsState === "pending"
          ? new Promise(() => undefined)
          : mocks.credentialsState === "failed"
            ? Promise.reject(new Error("forbidden"))
            : Promise.resolve(
                (async function* () {
                  for (const page of mocks.clientPages)
                    yield { result: { items: page } };
                })(),
              ),
    },
  }),
}));

vi.mock("@/contexts/Auth", () => ({ useIsPlatformAdmin: () => false }));
vi.mock("@/contexts/Fetcher", () => ({
  useFetcher: () => ({ fetch: vi.fn() }),
}));

vi.mock(
  "@gram/client/react-query/newRemoteSessionClientCallbackUrl.js",
  () => ({
    useNewRemoteSessionClientCallbackUrl: () => ({
      data: { callbackUrl: "https://app.example.com/oauth/callback" },
      isError: false,
    }),
  }),
);

vi.mock("@gram/client/react-query/remoteSessionClients.js", () => ({
  invalidateAllRemoteSessionClients: () => Promise.resolve(),
}));

vi.mock("@gram/client/react-query/remoteSessionIssuers.js", () => ({
  invalidateAllRemoteSessionIssuers: vi.fn(),
  useRemoteSessionIssuersInfinite: () => ({
    data: { pages: [{ result: { items: mocks.pickableIssuers } }] },
    isFetching: false,
    isError: false,
    hasNextPage: false,
    isFetchingNextPage: false,
    fetchNextPage: vi.fn(),
  }),
}));

vi.mock("@gram/client/react-query/remoteSessionIssuer.js", () => ({
  useRemoteSessionIssuer: ({ id }: { id: string }) => ({
    data: (mocks.pickableIssuers as { id: string }[]).find(
      (issuer) => issuer.id === id,
    ),
    isError: false,
  }),
}));

vi.mock("@gram/client/react-query/authClients.js", () => ({
  invalidateAllAuthClients: () => Promise.resolve(),
}));

vi.mock("@gram/client/react-query/attachAuthClientToMcpServer.js", () => ({
  useAttachAuthClientToMcpServerMutation: () => ({
    mutate: mocks.attach,
    isPending: false,
  }),
}));

vi.mock("@gram/client/react-query/createAuthClient.js", () => ({
  useCreateAuthClientMutation: (options: {
    onError?: (error: Error) => void;
  }) => {
    mocks.createOptions = options;
    return { mutate: mocks.create, isPending: false };
  },
}));

vi.mock("@/lib/authorization-servers", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/authorization-servers")>()),
  useAllRemoteSessionClients: () => ({
    items: mocks.registrations,
    isLoading: false,
    isError: mocks.registrationsFailed,
    error: null,
    refetch: vi.fn(),
  }),
  useRemoteSessionIssuersByIds: () => ({
    items: mocks.issuers,
    isLoading: mocks.issuersLoading,
    isError: mocks.issuersFailed,
    refetch: vi.fn(),
  }),
  useProtectedResourceMetadata: () => ({
    status: mocks.authorizationServers ? "available" : "unavailable",
    metadata: mocks.authorizationServers
      ? { authorizationServers: mocks.authorizationServers }
      : null,
  }),
}));

function client(overrides: Record<string, unknown>) {
  return {
    id: "client-1",
    name: "Shared token",
    clientType: "static_credential",
    authClientSource: "admin",
    enabled: true,
    personal: false,
    headers: [],
    servers: [
      {
        id: "other-server",
        projectId: "project-1",
        public: false,
        name: "GitHub",
      },
    ],
    createdAt: new Date(),
    updatedAt: new Date(),
    ...overrides,
  };
}

function renderSheet(tunneled = false) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <TooltipProvider>
        <MemoryRouter>
          <AddCredentialSheet
            mcpServerId="this-server"
            projectId="project-1"
            remoteMcpServerId="remote-1"
            tunneled={tunneled}
            onOpenChange={() => undefined}
          />
        </MemoryRouter>
      </TooltipProvider>
    </QueryClientProvider>,
  );
  return queryClient;
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  mocks.registrationsFailed = false;
  mocks.registrations = [];
  mocks.issuers = [];
  mocks.issuersLoading = false;
  mocks.issuersFailed = false;
  mocks.authorizationServers = undefined;
  mocks.extraRegistrations = [];
  mocks.credentialsState = "ok";
  mocks.pickableIssuers = [];
});

describe("AddCredentialSheet", () => {
  it("marks the name as required and explains why an empty form cannot be added", () => {
    mocks.clientPages = [];
    renderSheet();
    fireEvent.click(screen.getByRole("radio", { name: /^Static credential/ }));
    expect(
      screen.getByLabelText("Name (required)").hasAttribute("required"),
    ).toBe(true);
    expect(
      screen.getByText("Give the credential a name people will recognize."),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("button", { name: "Add credential" })
        .hasAttribute("disabled"),
    ).toBe(true);
    fireEvent.change(screen.getByLabelText("Name (required)"), {
      target: { value: "   " },
    });
    expect(
      screen
        .getByRole("button", { name: "Add credential" })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(
      screen.getByText("Give the credential a name people will recognize."),
    ).toBeTruthy();
  });

  it("waits for reusable credentials before asking for a selection", async () => {
    mocks.clientPages = [[client({ id: "shared", name: "Shared token" })]];
    renderSheet();

    expect(screen.getByText("Loading credentials…")).toBeTruthy();
    expect(screen.queryByText("Choose a credential.")).toBeNull();
    expect(await screen.findByText("Choose a credential.")).toBeTruthy();
    expect(screen.getByLabelText("Credential (required)")).toBeTruthy();
  });

  it("offers only credentials this server can share", async () => {
    mocks.clientPages = [
      [client({ id: "shared", name: "Shared token" })],
      [
        client({
          id: "already-here",
          name: "Already here",
          servers: [
            { id: "this-server", projectId: "project-1", public: false },
          ],
        }),
        client({
          id: "other-project",
          name: "Other project",
          projectId: "project-2",
        }),
        client({ id: "second-page", name: "Second page token" }),
      ],
    ];
    renderSheet();

    fireEvent.click(await screen.findByRole("combobox"));
    expect(
      screen.getByRole("option", { name: /Second page token/ }),
    ).toBeTruthy();
    expect(screen.getByRole("option", { name: /Shared token/ })).toBeTruthy();
    expect(screen.queryByRole("option", { name: /Already here/ })).toBeNull();
    expect(screen.queryByRole("option", { name: /Other project/ })).toBeNull();
  });

  it.each([false, true])(
    "preserves a stale existing selection after refetch (other candidates: %s)",
    async (hasOtherCandidate) => {
      mocks.clientPages = [[client({ id: "selected" })]];
      const queryClient = renderSheet();

      fireEvent.click(await screen.findByRole("combobox"));
      fireEvent.click(screen.getByRole("option", { name: /Shared token/ }));
      expect(
        screen
          .getByRole("button", { name: "Add credential" })
          .hasAttribute("disabled"),
      ).toBe(false);

      mocks.clientPages = hasOtherCandidate
        ? [[client({ id: "other", name: "Other token" })]]
        : [];
      await act(async () => {
        await queryClient.invalidateQueries();
      });

      expect(
        screen
          .getByRole("radio", { name: /Existing credential/ })
          .getAttribute("aria-checked"),
      ).toBe("true");
      expect(screen.queryByLabelText("Name (required)")).toBeNull();
      expect(
        await screen.findByText(/This credential is no longer available/),
      ).toBeTruthy();
      const submit = screen.getByRole("button", { name: "Add credential" });
      expect(submit.hasAttribute("disabled")).toBe(true);
      fireEvent.click(submit);
      expect(mocks.attach).not.toHaveBeenCalled();
      expect(mocks.create).not.toHaveBeenCalled();
    },
  );

  it("creates a static credential offered on this server", () => {
    mocks.clientPages = [];
    renderSheet();

    fireEvent.click(screen.getByRole("radio", { name: /^Static credential/ }));
    fireEvent.change(screen.getByLabelText("Name (required)"), {
      target: { value: "Engineering token" },
    });
    fireEvent.change(screen.getByLabelText("Value for Authorization"), {
      target: { value: "Bearer secret" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Add credential" }));

    expect(mocks.create).toHaveBeenCalledWith({
      request: {
        createAuthClientRequestBody: {
          clientType: "static_credential",
          name: "Engineering token",
          projectId: "project-1",
          remoteSessionClientId: undefined,
          headers: [
            {
              name: "Authorization",
              isSecret: true,
              isRequired: false,
              value: "Bearer secret",
              valueFromRequestHeader: undefined,
            },
          ],
          mcpServerIds: ["this-server"],
        },
      },
    });
  });

  it("offers no header credentials on a tunneled server", async () => {
    mocks.clientPages = [
      [
        client({ id: "static", name: "Static token" }),
        client({
          id: "forwarded",
          name: "Forwarded token",
          clientType: "pass_through",
        }),
        client({
          id: "service",
          name: "Robot account",
          clientType: "service_account",
        }),
      ],
    ];
    renderSheet(true);

    expect(
      screen.queryByRole("radio", { name: /^Static credential/ }),
    ).toBeNull();
    expect(
      screen.queryByRole("radio", { name: /^Caller-supplied header/ }),
    ).toBeNull();
    expect(
      screen.getByRole("radio", { name: /^Service account/ }),
    ).toBeTruthy();

    fireEvent.click(await screen.findByRole("combobox"));
    expect(screen.getByRole("option", { name: /Robot account/ })).toBeTruthy();
    expect(screen.queryByRole("option", { name: /Static token/ })).toBeNull();
    expect(
      screen.queryByRole("option", { name: /Forwarded token/ }),
    ).toBeNull();
  });

  it("leaves out reuse when no other server has a credential to share", async () => {
    mocks.clientPages = [];
    renderSheet();

    await waitFor(() =>
      expect(
        screen.queryByRole("radio", { name: /Existing credential/ }),
      ).toBeNull(),
    );
    expect(
      screen
        .getByRole("radio", { name: /^Service account/ })
        .getAttribute("aria-checked"),
    ).toBe("true");
  });

  it("says when sign-ins could not be loaded", () => {
    mocks.clientPages = [];
    mocks.registrationsFailed = true;
    renderSheet();

    fireEvent.click(screen.getByRole("radio", { name: /^Service account/ }));
    expect(screen.getByText(/Sign-ins could not be loaded/)).toBeTruthy();
    expect(screen.queryByText(/No sign-in that gets its own token/)).toBeNull();
  });

  describe("sign-ins", () => {
    const signInMocks = () => {
      mocks.clientPages = [];
      mocks.issuers = [
        { id: "linear", issuer: "https://mcp.linear.app/", name: "Linear" },
        { id: "notion", issuer: "https://mcp.notion.com", name: "Notion" },
      ];
      mocks.registrations = [
        {
          id: "01a1a312",
          clientId: "01a1a312",
          credentialOwner: "subject",
          remoteSessionIssuerId: "linear",
        },
        {
          id: "01a19e9a",
          clientId: "oacli_notion",
          credentialOwner: "subject",
          remoteSessionIssuerId: "notion",
        },
      ];
    };
    const picker = () => screen.getByLabelText("Copy from (required)");
    const chooseOwnAccount = () => {
      fireEvent.click(
        screen.getByRole("radio", { name: /^Each person's own account/ }),
      );
      fireEvent.click(
        screen.getByRole("radio", { name: /^New from existing/ }),
      );
    };
    const openPicker = () => {
      chooseOwnAccount();
      fireEvent.click(picker());
    };

    it("offers the upstream's authorization server, by name", async () => {
      signInMocks();
      mocks.authorizationServers = ["https://mcp.linear.app"];
      renderSheet();
      openPicker();

      expect(screen.getByRole("option", { name: /Linear/ })).toBeTruthy();
      expect(screen.queryByRole("option", { name: /Notion/ })).toBeNull();
      // The client ID is secondary text, never the name.
      // Short enough to show in full: once visibly, once for screen readers.
      expect(screen.getAllByText("01a1a312")).toHaveLength(2);
      expect(await screen.findByText("Not used on any server")).toBeTruthy();
    });

    it("keeps the other sign-ins one click away", () => {
      signInMocks();
      mocks.authorizationServers = ["https://mcp.linear.app"];
      renderSheet();
      chooseOwnAccount();
      fireEvent.click(screen.getByRole("button", { name: "Show all" }));
      fireEvent.click(picker());

      expect(screen.getByRole("option", { name: /Notion/ })).toBeTruthy();
    });

    it("says what to register when no sign-in matches", () => {
      signInMocks();
      mocks.authorizationServers = ["https://auth.example.com"];
      renderSheet();
      chooseOwnAccount();

      expect(
        screen.getByText(
          /with auth\.example\.com can be used as a starting point yet/,
        ),
      ).toBeTruthy();
      expect(screen.queryByLabelText("Copy from (required)")).toBeNull();
      expect(screen.queryByText(/Showing sign-ins for/)).toBeNull();
      expect(screen.getByRole("button", { name: "Show all" })).toBeTruthy();
    });

    it("tells issuers apart by query and fragment", () => {
      signInMocks();
      mocks.issuers = [
        {
          id: "linear",
          issuer: "https://issuer.example/",
          name: "Tenant-less",
        },
        {
          id: "notion",
          issuer: "https://issuer.example/?tenant=a",
          name: "Tenant A",
        },
      ];
      mocks.authorizationServers = ["https://issuer.example?tenant=a"];
      renderSheet();
      openPicker();

      expect(screen.getByRole("option", { name: /Tenant A/ })).toBeTruthy();
      expect(screen.queryByRole("option", { name: /Tenant-less/ })).toBeNull();
    });

    it("describes every server the upstream names", () => {
      signInMocks();
      mocks.issuers = [
        ...mocks.issuers,
        { id: "other", issuer: "https://other.example", name: "Other" },
      ];
      mocks.registrations = [
        ...mocks.registrations,
        {
          id: "01a17e7e",
          clientId: "other",
          credentialOwner: "subject",
          remoteSessionIssuerId: "other",
        },
      ];
      mocks.authorizationServers = [
        "https://mcp.linear.app",
        "https://mcp.linear.app/",
        " ",
        "https://mcp.notion.com",
      ];
      renderSheet();
      openPicker();

      expect(screen.getByRole("option", { name: /Linear/ })).toBeTruthy();
      expect(screen.getByRole("option", { name: /Notion/ })).toBeTruthy();
      expect(screen.queryByRole("option", { name: /Other/ })).toBeNull();
      expect(
        screen.getByText(
          /Showing sign-ins for mcp\.linear\.app and mcp\.notion\.com,/,
        ),
      ).toBeTruthy();
    });

    it("shows matches after a failed lookup, the rest behind Show all", () => {
      signInMocks();
      mocks.issuers = [mocks.issuers[0]];
      mocks.issuersFailed = true;
      mocks.authorizationServers = ["https://mcp.linear.app"];
      renderSheet();
      openPicker();

      expect(screen.queryByText(/Sign-ins could not be loaded/)).toBeNull();
      expect(screen.queryByRole("option", { name: /oacli_notion/ })).toBeNull();
      fireEvent.click(screen.getByRole("option", { name: /Linear/ }));

      fireEvent.click(screen.getByRole("button", { name: "Show all" }));
      fireEvent.click(picker());
      expect(screen.getByRole("option", { name: /oacli_notion/ })).toBeTruthy();
    });

    it("says a failed lookup failed when nothing matches", () => {
      signInMocks();
      mocks.issuers = [];
      mocks.issuersFailed = true;
      mocks.authorizationServers = ["https://mcp.linear.app"];
      renderSheet();
      chooseOwnAccount();

      expect(screen.getByText(/Sign-ins could not be loaded/)).toBeTruthy();
      expect(screen.queryByText(/can be used as a starting point/)).toBeNull();
      expect(screen.queryByRole("button", { name: "Show all" })).toBeNull();
    });

    it("lets no hidden selection through when a lookup then fails", () => {
      signInMocks();
      mocks.authorizationServers = ["https://auth.example.com"];
      renderSheet();
      chooseOwnAccount();
      fireEvent.click(screen.getByRole("button", { name: "Show all" }));
      fireEvent.click(picker());
      fireEvent.click(screen.getByRole("option", { name: /Linear/ }));
      fireEvent.change(screen.getByLabelText("Name (required)"), {
        target: { value: "Team sign-in" },
      });
      expect(
        screen
          .getByRole("button", { name: "Add credential" })
          .hasAttribute("disabled"),
      ).toBe(false);

      mocks.issuersFailed = true;
      fireEvent.change(screen.getByLabelText("Name (required)"), {
        target: { value: "Team sign-ins" },
      });

      expect(screen.getByText(/Sign-ins could not be loaded/)).toBeTruthy();
      expect(
        screen
          .getByRole("button", { name: "Add credential" })
          .hasAttribute("disabled"),
      ).toBe(true);
    });

    it("lists everything after a failed lookup when the upstream names none", () => {
      signInMocks();
      mocks.issuers = [];
      mocks.issuersFailed = true;
      renderSheet();
      openPicker();

      expect(screen.queryByText(/Sign-ins could not be loaded/)).toBeNull();
      expect(screen.getByRole("option", { name: /01a1a312/ })).toBeTruthy();
      expect(screen.getByRole("option", { name: /oacli_notion/ })).toBeTruthy();
    });

    it("hides the narrowing note until the sign-ins are shown", () => {
      signInMocks();
      mocks.issuersLoading = true;
      mocks.authorizationServers = ["https://mcp.linear.app"];
      renderSheet();
      chooseOwnAccount();

      expect(screen.getByText("Loading sign-ins…")).toBeTruthy();
      expect(screen.queryByText(/Showing sign-ins for/)).toBeNull();
    });

    it("names the registration on the closed picker", () => {
      signInMocks();
      mocks.authorizationServers = ["https://mcp.linear.app"];
      renderSheet();
      openPicker();
      fireEvent.click(screen.getByRole("option", { name: /Linear/ }));

      expect(picker().textContent).toContain("Linear");
      expect(picker().textContent).not.toContain("mcp.linear.app");
    });

    describe("Show only", () => {
      const pickFromAll = (option: RegExp) => {
        signInMocks();
        mocks.authorizationServers = ["https://mcp.linear.app"];
        renderSheet();
        chooseOwnAccount();
        fireEvent.click(screen.getByRole("button", { name: "Show all" }));
        fireEvent.click(picker());
        fireEvent.click(screen.getByRole("option", { name: option }));
        fireEvent.click(
          screen.getByRole("button", { name: "Show only mcp.linear.app" }),
        );
      };

      it("keeps a selection in the narrowed list", () => {
        pickFromAll(/Linear/);

        expect(picker().textContent).toContain("Linear");
      });

      it("clears a selection outside the narrowed list for good", () => {
        pickFromAll(/Notion/);
        expect(picker().textContent).toContain("Choose a sign-in to copy");

        fireEvent.click(screen.getByRole("button", { name: "Show all" }));
        expect(picker().textContent).toContain("Choose a sign-in to copy");
      });
    });

    it("offers no toggle once the upstream names nothing", () => {
      signInMocks();
      mocks.authorizationServers = ["https://mcp.linear.app"];
      renderSheet();
      chooseOwnAccount();
      fireEvent.click(screen.getByRole("button", { name: "Show all" }));

      mocks.authorizationServers = undefined;
      fireEvent.change(screen.getByLabelText("Name (required)"), {
        target: { value: "Rerender" },
      });

      expect(picker()).toBeTruthy();
      expect(screen.queryByText(/Showing/)).toBeNull();
      expect(screen.queryByRole("button", { name: /^Show / })).toBeNull();
    });

    it("treats a blank-only list as naming no server", () => {
      signInMocks();
      mocks.authorizationServers = [" "];
      renderSheet();
      openPicker();

      expect(screen.getByRole("option", { name: /Linear/ })).toBeTruthy();
      expect(screen.getByRole("option", { name: /Notion/ })).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Show all" })).toBeNull();
    });

    it("offers every sign-in when the upstream names none", () => {
      signInMocks();
      renderSheet();
      openPicker();

      expect(screen.getByRole("option", { name: /Linear/ })).toBeTruthy();
      expect(screen.getByRole("option", { name: /Notion/ })).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Show all" })).toBeNull();
    });

    it("tells unnamed registrations of one server apart", () => {
      signInMocks();
      mocks.registrations = [
        ...mocks.registrations,
        {
          id: "01a16996",
          clientId: "second",
          credentialOwner: "subject",
          remoteSessionIssuerId: "linear",
        },
      ];
      mocks.authorizationServers = ["https://mcp.linear.app"];
      renderSheet();
      openPicker();

      // Short enough to show in full: once visibly, once for screen readers.
      expect(screen.getAllByText("01a1a312")).toHaveLength(2);
      expect(screen.getAllByText("second")).toHaveLength(2);
    });

    describe("copies of one client on different servers", () => {
      const copies = () => {
        signInMocks();
        mocks.registrations = [
          ...mocks.registrations,
          {
            id: "sign-in-a",
            clientId: "shared-app.apps.example.com",
            credentialOwner: "subject",
            remoteSessionIssuerId: "linear",
            scope: [
              "openid",
              "https://www.example-apis.com/auth/tasks.readonly",
              "https://www.example-apis.com/auth/notes",
              "https://www.example-apis.com/auth/files.readonly",
            ],
          },
          {
            id: "sign-in-b",
            clientId: "shared-app.apps.example.com",
            credentialOwner: "subject",
            remoteSessionIssuerId: "linear",
          },
          ...mocks.extraRegistrations.map((id) => ({
            id,
            clientId: `${id}-client`,
            credentialOwner: "subject",
            remoteSessionIssuerId: "linear",
          })),
        ];
        mocks.clientPages = [
          [
            client({
              id: "calendar-credential",
              name: "Calendar accounts",
              clientType: "remote_session",
              remoteSessionClientId: "sign-in-a",
              servers: [
                {
                  id: "calendar",
                  projectId: "project-1",
                  public: false,
                  name: "Calendar",
                },
              ],
            }),
            client({
              id: "drive-credential",
              name: "Drive accounts",
              clientType: "remote_session",
              remoteSessionClientId: "sign-in-b",
              servers: [
                {
                  id: "drive",
                  projectId: "project-1",
                  public: false,
                  name: "Drive",
                },
              ],
            }),
          ],
        ];
        mocks.authorizationServers = ["https://mcp.linear.app"];
        renderSheet();
        openPicker();
      };

      it("names each by its credential and the servers that use it", async () => {
        copies();
        const calendar = await screen.findByRole("option", {
          name: /Calendar accounts/,
        });
        const drive = screen.getByRole("option", { name: /Drive accounts/ });
        expect(calendar.textContent).toContain("Used on Calendar");
        expect(drive.textContent).toContain("Used on Drive");
        expect(screen.getAllByText("shared-app.apps.example.…")).toHaveLength(
          2,
        );
        expect(screen.getAllByText("shared-app.apps.example.com")).toHaveLength(
          2,
        );

        fireEvent.click(drive);
        expect(picker().textContent).toContain("Drive accounts");
        // The name and a short client ID; "Used on" moves to the hover title.
        expect(picker().textContent).not.toContain("Used on Drive");
        expect(
          within(picker()).getByTitle("Drive accounts · Used on Drive"),
        ).toBeTruthy();
        expect(
          within(picker()).getByText("shared-app.apps.example.…"),
        ).toBeTruthy();
        expect(
          within(picker()).getByText("shared-app.apps.example.com"),
        ).toBeTruthy();
      });

      it("shows the full client ID on hover without closing the list", async () => {
        copies();
        const drive = await screen.findByRole("option", {
          name: /Drive accounts/,
        });
        const short = within(drive).getByText("shared-app.apps.example.…");
        fireEvent.pointerMove(short, { pointerType: "mouse" });
        const tooltip = await screen.findByRole("tooltip");
        expect(tooltip.textContent).toContain("shared-app.apps.example.com");
        // Dotted at rest, and marked open for its solid hover style.
        expect(short.className).toContain("decoration-dotted");
        expect(short.getAttribute("data-state")).toMatch(/open$/);
        // Below the ID, from its start, on one line where it fits.
        const content = document.querySelector('[data-slot="tooltip-content"]');
        expect(content?.getAttribute("data-side")).toBe("bottom");
        expect(content?.getAttribute("data-align")).toBe("start");
        expect(content?.className).toContain("max-w-[calc(100vw-2rem)]");
        expect(content?.className).not.toContain("max-w-sm");
        expect(screen.getByRole("option", { name: /Drive accounts/ })).toBe(
          drive,
        );

        // Clicking the ID still picks its row.
        fireEvent.click(short);
        expect(picker().textContent).toContain("Drive accounts");
      });

      it("counts each sign-in's scopes and lists them on hover", async () => {
        copies();
        const calendar = await screen.findByRole("option", {
          name: /Calendar accounts/,
        });
        const drive = screen.getByRole("option", { name: /Drive accounts/ });
        expect(within(drive).getByText("No scopes set")).toBeTruthy();
        expect(drive.textContent).toContain(
          "Requests what the MCP server asks for at each sign-in.",
        );
        // Every scope is read out, not only the count.
        expect(calendar.textContent).toContain(
          "4 scopes: openid, tasks.readonly, notes, files.readonly",
        );

        fireEvent.pointerMove(within(calendar).getByText("4 scopes"), {
          pointerType: "mouse",
        });
        const tooltip = await screen.findByRole("tooltip");
        expect(tooltip.textContent).toContain("tasks.readonly");
        const content = document.querySelector('[data-slot="tooltip-content"]');
        expect(content?.getAttribute("data-side")).toBe("bottom");
        expect(
          [...(content?.querySelectorAll("li") ?? [])].map(
            (item) => item.textContent,
          ),
        ).toEqual(["openid", "tasks.readonly", "notes", "files.readonly"]);

        fireEvent.click(calendar);
        expect(within(picker()).getByText("4 scopes")).toBeTruthy();
      });

      // The list offers search once it holds more than four sign-ins.
      const search = async (text: string) => {
        mocks.extraRegistrations = ["extra-1", "extra-2"];
        copies();
        await screen.findByRole("option", { name: /Drive accounts/ });
        fireEvent.change(screen.getByPlaceholderText("Search sign-ins…"), {
          target: { value: text },
        });
      };

      // The picker is open before the credentials load, and item values
      // (sign-in ids) contain none of the searched words.
      it("finds a sign-in by its credential's full name once credentials load", async () => {
        await search("Drive accounts");
        expect(
          screen.getByRole("option", { name: /Drive accounts/ }),
        ).toBeTruthy();
        expect(
          screen.queryByRole("option", { name: /Calendar accounts/ }),
        ).toBeNull();
        expect(screen.getAllByRole("option")).toHaveLength(1);
      });

      it("keeps only the rows used on a searched server", async () => {
        await search("Calendar");
        const options = screen.getAllByRole("option");
        expect(options).toHaveLength(1);
        expect(options[0]!.textContent).toContain("Used on Calendar");
      });

      it("keeps every row whose client ID matches a fragment", async () => {
        await search("shared-app");
        expect(
          screen
            .getAllByRole("option")
            .map((option) => option.textContent ?? ""),
        ).toEqual([
          expect.stringContaining("Calendar accounts"),
          expect.stringContaining("Drive accounts"),
        ]);
      });

      it("keeps only the rows with a searched scope", async () => {
        await search("tasks");
        const options = screen.getAllByRole("option");
        expect(options).toHaveLength(1);
        expect(options[0]!.textContent).toContain("Calendar accounts");
      });

      it("says when nothing matches", async () => {
        await search("Drive nowhere");
        expect(screen.queryAllByRole("option")).toHaveLength(0);
        expect(screen.getByText("No sign-ins match.")).toBeTruthy();
      });

      it("finds a sign-in by its client ID", async () => {
        await search("extra-2-client");
        expect(screen.getAllByRole("option")).toHaveLength(1);
        expect(screen.getAllByText("extra-2-client").length).toBeGreaterThan(0);
      });

      it.each(["pending", "failed"] as const)(
        "claims nothing about servers while credentials are %s",
        async (state) => {
          mocks.credentialsState = state;
          copies();
          const options = await screen.findAllByRole("option");
          expect(options.length).toBeGreaterThan(0);
          expect(screen.queryByText(/Used on/)).toBeNull();
          expect(screen.queryByText(/Not used on any server/)).toBeNull();
          // Picking still works.
          fireEvent.click(options[0]!);
          expect(picker().textContent).toContain("Linear");
        },
      );

      it("falls back to the sign-in's own name, then the authorization server", async () => {
        mocks.extraRegistrations = [];
        signInMocks();
        mocks.registrations = [
          {
            id: "named",
            clientId: "named-client",
            displayName: "Support team sign-in",
            credentialOwner: "subject",
            remoteSessionIssuerId: "linear",
          },
          {
            id: "unnamed",
            clientId: "unnamed-client",
            credentialOwner: "subject",
            remoteSessionIssuerId: "linear",
          },
        ];
        mocks.authorizationServers = ["https://mcp.linear.app"];
        renderSheet();
        openPicker();
        expect(
          await screen.findByRole("option", { name: /^Support team sign-in/ }),
        ).toBeTruthy();
        expect(screen.getByRole("option", { name: /^Linear/ })).toBeTruthy();
      });
    });
  });

  describe("personal sign-ins are never shared", () => {
    const existingSignIn = {
      id: "stored-sign-in",
      clientId: "linear-app",
      credentialOwner: "subject",
      remoteSessionIssuerId: "linear",
      tokenEndpointAuthMethod: "client_secret_post",
      scope: ["read", "write"],
      audience: "https://api.linear.app",
      projectId: "project-1",
    };
    const made = {
      id: "new-sign-in",
      clientId: "linear-app",
      projectId: "project-1",
    };
    const setup = () => {
      mocks.clientPages = [];
      mocks.issuers = [
        { id: "linear", issuer: "https://mcp.linear.app/", name: "Linear" },
      ];
      mocks.registrations = [existingSignIn];
      mocks.createSignIn.mockResolvedValue(made);
      mocks.createDocumentSignIn.mockResolvedValue(made);
      mocks.deleteSignIn.mockResolvedValue(undefined);
    };
    const startFromExisting = () => {
      fireEvent.click(
        screen.getByRole("radio", { name: /^Each person's own account/ }),
      );
      fireEvent.click(
        screen.getByRole("radio", { name: /^New from existing/ }),
      );
      fireEvent.click(screen.getByLabelText("Copy from (required)"));
      fireEvent.click(screen.getByRole("option", { name: /Linear/ }));
      fireEvent.change(screen.getByLabelText("Name (required)"), {
        target: { value: "Linear for engineering" },
      });
    };
    const add = () =>
      fireEvent.click(screen.getByRole("button", { name: "Add credential" }));
    const clientSettings = () =>
      screen.getByRole("button", { name: /^Client settings/ });
    const expandClientSettings = () => fireEvent.click(clientSettings());
    // What the header shows, without the full client ID read to screen readers.
    const clientSettingsText = () => {
      const header = clientSettings().cloneNode(true) as HTMLElement;
      header.querySelectorAll(".sr-only").forEach((node) => node.remove());
      return header.textContent;
    };

    it("leaves a personal sign-in out of the credentials to share, and keeps the rest", async () => {
      mocks.clientPages = [
        [
          client({
            id: "personal",
            name: "Linear accounts",
            clientType: "remote_session",
          }),
          client({
            id: "service",
            name: "Robot account",
            clientType: "service_account",
          }),
          client({ id: "static", name: "Static token" }),
        ],
      ];
      renderSheet();

      fireEvent.click(await screen.findByRole("combobox"));
      expect(
        screen.queryByRole("option", { name: /Linear accounts/ }),
      ).toBeNull();
      expect(
        screen.getByRole("option", { name: /Robot account/ }),
      ).toBeTruthy();
      expect(screen.getByRole("option", { name: /Static token/ })).toBeTruthy();
    });

    it("says a sign-in started from another is an independent copy", () => {
      setup();
      renderSheet();
      fireEvent.click(
        screen.getByRole("radio", { name: /^Each person's own account/ }),
      );
      expect(
        screen.getByText(
          "Reuse an OAuth app another MCP already uses. Copies its Authorization Server, client ID and secret. You can change the scopes.",
        ).className,
      ).not.toContain("truncate");
      fireEvent.click(
        screen.getByRole("radio", { name: /^New from existing/ }),
      );

      expect(
        screen.getByText(
          /independent copy of its settings, not a shared sign-in/,
        ),
      ).toBeTruthy();
    });

    it("fills the form from the stored sign-in and creates a new one for the credential", async () => {
      setup();
      renderSheet();
      startFromExisting();
      expandClientSettings();

      expect(
        (screen.getByPlaceholderText("client_abc123") as HTMLInputElement)
          .value,
      ).toBe("linear-app");
      // The stored secret is never fetched or shown: the field starts empty.
      expect(
        (
          screen.getByPlaceholderText(
            "Leave blank to copy the stored secret",
          ) as HTMLInputElement
        ).value,
      ).toBe("");
      expect(
        screen.getByRole("button", { name: "Remove read from selection" }),
      ).toBeTruthy();
      expect(
        screen.getByRole("button", { name: "Remove write from selection" }),
      ).toBeTruthy();
      const check = screen
        .getAllByRole("alert")
        .find((alert) => alert.textContent?.includes("Check the scopes"));
      expect(check?.textContent).toContain(
        "Copied from Linear. Remove any this server does not need and add any it does.",
      );
      expect(
        (
          screen.getByPlaceholderText(
            "https://api.example.com",
          ) as HTMLInputElement
        ).value,
      ).toBe("https://api.linear.app");

      add();
      await waitFor(() => expect(mocks.create).toHaveBeenCalled());
      expect(mocks.createSignIn).toHaveBeenCalledWith({
        createRemoteSessionClientForm: {
          remoteSessionIssuerId: "linear",
          clientId: "linear-app",
          clientSecret: undefined,
          templateClientId: "stored-sign-in",
          tokenEndpointAuthMethod: "client_secret_post",
          scope: ["read", "write"],
          audience: "https://api.linear.app",
        },
      });
      expect(mocks.create.mock.calls[0]![0]).toEqual({
        request: {
          createAuthClientRequestBody: {
            clientType: "remote_session",
            name: "Linear for engineering",
            projectId: "project-1",
            remoteSessionClientId: "new-sign-in",
            headers: [],
            mcpServerIds: ["this-server"],
          },
        },
      });
      expect(mocks.attach).not.toHaveBeenCalled();
    });

    it("sends reviewed edits and copies no secret for a different client ID", async () => {
      setup();
      renderSheet();
      startFromExisting();
      expandClientSettings();
      fireEvent.change(screen.getByPlaceholderText("client_abc123"), {
        target: { value: "another-app" },
      });
      fireEvent.change(
        screen.getByPlaceholderText("Secret for this client ID"),
        {
          target: { value: "typed-secret" },
        },
      );
      fireEvent.click(
        screen.getByRole("button", { name: "Remove write from selection" }),
      );
      expect(screen.queryByText(/Check the scopes/)).toBeNull();
      expect(screen.getByText(/no secret is copied/)).toBeTruthy();

      add();
      await waitFor(() => expect(mocks.create).toHaveBeenCalled());
      expect(mocks.createSignIn).toHaveBeenCalledWith({
        createRemoteSessionClientForm: expect.objectContaining({
          clientId: "another-app",
          clientSecret: "typed-secret",
          templateClientId: undefined,
          scope: ["read"],
        }),
      });
    });

    it("shows the copied scopes right under the picker, once a sign-in is picked", () => {
      setup();
      renderSheet();
      fireEvent.click(
        screen.getByRole("radio", { name: /^Each person's own account/ }),
      );
      fireEvent.click(
        screen.getByRole("radio", { name: /^New from existing/ }),
      );
      expect(screen.queryByRole("combobox", { name: "Scopes" })).toBeNull();
      fireEvent.click(screen.getByLabelText("Copy from (required)"));
      fireEvent.click(screen.getByRole("option", { name: /Linear/ }));

      const scopes = screen.getByRole("combobox", { name: "Scopes" });
      const copyNote = screen.getByText(/independent copy of its settings/);
      const follows = (a: Element, b: Element) =>
        !!(a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
      expect(follows(copyNote, scopes)).toBe(true);
      expect(follows(scopes, clientSettings())).toBe(true);
    });

    describe("client settings", () => {
      it("are collapsed after a pick, summarized from the copied values", () => {
        setup();
        renderSheet();
        startFromExisting();
        const header = clientSettings();
        expect(header.getAttribute("aria-expanded")).toBe("false");
        expect(clientSettingsText()).toContain(
          "Copied from Linear: client ID linear-app, stored secret, secret in request body, audience https://api.linear.app",
        );
        expect(screen.queryByPlaceholderText("client_abc123")).toBeNull();
        expect(
          screen.queryByPlaceholderText("https://api.example.com"),
        ).toBeNull();
      });

      it("show every copied field when expanded", () => {
        setup();
        mocks.registrations = [
          { ...existingSignIn, callbackUrl: "https://example.test/callback" },
        ];
        renderSheet();
        startFromExisting();
        expandClientSettings();
        expect(clientSettings().getAttribute("aria-expanded")).toBe("true");
        expect(screen.getByText("Redirect URI")).toBeTruthy();
        expect(screen.getByText("https://example.test/callback")).toBeTruthy();
        expect(screen.getByPlaceholderText("client_abc123")).toBeTruthy();
        expect(screen.getByText("Client secret")).toBeTruthy();
        expect(screen.getByText("Token endpoint auth method")).toBeTruthy();
        expect(
          (
            screen.getByPlaceholderText(
              "https://api.example.com",
            ) as HTMLInputElement
          ).value,
        ).toBe("https://api.linear.app");
      });

      it("keep an edit after collapsing, and send it", async () => {
        setup();
        renderSheet();
        startFromExisting();
        expandClientSettings();
        fireEvent.change(screen.getByPlaceholderText("client_abc123"), {
          target: { value: "another-app" },
        });
        fireEvent.change(
          screen.getByPlaceholderText("Secret for this client ID"),
          { target: { value: "typed-secret" } },
        );
        expandClientSettings();
        expect(clientSettings().getAttribute("aria-expanded")).toBe("false");
        expect(clientSettingsText()).toContain(
          "client ID another-app, new secret entered, secret in request body",
        );

        add();
        await waitFor(() => expect(mocks.create).toHaveBeenCalled());
        expect(mocks.createSignIn).toHaveBeenCalledWith({
          createRemoteSessionClientForm: expect.objectContaining({
            clientId: "another-app",
            clientSecret: "typed-secret",
          }),
        });
      });

      it("stay open while a field inside has a problem", () => {
        setup();
        renderSheet();
        startFromExisting();
        expandClientSettings();
        fireEvent.change(screen.getByPlaceholderText("client_abc123"), {
          target: { value: "" },
        });
        expandClientSettings();
        expect(clientSettings().getAttribute("aria-expanded")).toBe("true");
        expect(screen.getByPlaceholderText("client_abc123")).toBeTruthy();
        expect(screen.getByText("Enter the client ID.")).toBeTruthy();
      });

      it("collapse again when another sign-in is picked", () => {
        setup();
        mocks.registrations = [
          existingSignIn,
          { ...existingSignIn, id: "second-sign-in", clientId: "second-app" },
        ];
        renderSheet();
        fireEvent.click(
          screen.getByRole("radio", { name: /^Each person's own account/ }),
        );
        fireEvent.click(
          screen.getByRole("radio", { name: /^New from existing/ }),
        );
        fireEvent.click(screen.getByLabelText("Copy from (required)"));
        fireEvent.click(screen.getAllByRole("option", { name: /Linear/ })[0]!);
        expandClientSettings();
        expect(clientSettings().getAttribute("aria-expanded")).toBe("true");
        fireEvent.click(screen.getByLabelText("Copy from (required)"));
        fireEvent.click(screen.getAllByRole("option", { name: /Linear/ })[1]!);
        expect(clientSettings().getAttribute("aria-expanded")).toBe("false");
        expect(clientSettingsText()).toContain("client ID second-app");
      });
    });

    it("keeps every copied scope shown while they are edited", () => {
      setup();
      const many = Array.from({ length: 12 }, (_, i) => `scope-${i + 1}`);
      mocks.registrations = [{ ...existingSignIn, scope: many }];
      renderSheet();
      startFromExisting();
      const removers = () =>
        screen.getAllByRole("button", {
          name: /^Remove scope-\d+ from selection$/,
        });
      expect(removers()).toHaveLength(12);
      fireEvent.click(
        screen.getByRole("button", { name: "Remove scope-3 from selection" }),
      );
      expect(screen.queryByText(/Check the scopes/)).toBeNull();
      expect(removers()).toHaveLength(11);
      expect(screen.queryByText(/more$/)).toBeNull();
    });

    it("adds a typed scope after the copied ones", async () => {
      setup();
      renderSheet();
      startFromExisting();
      // The badges open the list; their remove buttons do not.
      fireEvent.click(
        screen.getByRole("button", { name: "Remove read from selection" })
          .parentElement!,
      );
      fireEvent.change(screen.getByPlaceholderText("Search options..."), {
        target: { value: "Issues:Read" },
      });
      fireEvent.click(
        screen.getByRole("option", { name: 'Create new option "Issues:Read"' }),
      );

      add();
      await waitFor(() => expect(mocks.create).toHaveBeenCalled());
      expect(mocks.createSignIn).toHaveBeenCalledWith({
        createRemoteSessionClientForm: expect.objectContaining({
          scope: ["read", "write", "Issues:Read"],
        }),
      });
    });

    it("registers a new hosted document rather than copying one", async () => {
      setup();
      mocks.issuers = [
        {
          id: "linear",
          issuer: "https://mcp.linear.app/",
          name: "Linear",
          clientIdMetadataDocumentSupported: true,
        },
      ];
      mocks.registrations = [
        {
          ...existingSignIn,
          clientId: "https://app.example.com/oauth/client-metadata/stored",
          clientIdMetadataUri:
            "https://app.example.com/oauth/client-metadata/stored",
          tokenEndpointAuthMethod: "none",
        },
      ];
      renderSheet();
      startFromExisting();
      expect(screen.queryByPlaceholderText("client_abc123")).toBeNull();

      add();
      await waitFor(() => expect(mocks.create).toHaveBeenCalled());
      expect(mocks.createSignIn).not.toHaveBeenCalled();
      expect(mocks.createDocumentSignIn).toHaveBeenCalledWith({
        createCimdForm: {
          remoteSessionIssuerId: "linear",
          scope: ["read", "write"],
          audience: "https://api.linear.app",
        },
      });
    });

    it.each([
      ["a shared credential", { credentialOwner: "self" }],
      ["one the provider rejected", { upstreamRejectedAt: new Date() }],
      [
        "one an identity provider connection manages",
        { identityProviderConnectionId: "connection-1" },
      ],
      [
        "one that signs with a key set",
        { tokenEndpointAuthMethod: "private_key_jwt" },
      ],
      [
        "a hosted document its provider no longer supports",
        {
          clientIdMetadataUri:
            "https://app.example.com/oauth/client-metadata/x",
        },
      ],
    ])("does not offer %s as a starting point", (_name, overrides) => {
      setup();
      mocks.registrations = [{ ...existingSignIn, ...overrides }];
      renderSheet();
      fireEvent.click(
        screen.getByRole("radio", { name: /^Each person's own account/ }),
      );
      fireEvent.click(
        screen.getByRole("radio", { name: /^New from existing/ }),
      );

      expect(screen.queryByLabelText("Copy from (required)")).toBeNull();
      expect(
        screen.getByText(/can be used as a starting point yet/),
      ).toBeTruthy();
    });

    it("reuses the sign-in it made when the credential is saved again, and removes it on cancel", async () => {
      setup();
      renderSheet();
      startFromExisting();

      add();
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(1));
      act(() => mocks.createOptions?.onError?.(new Error("save refused")));
      add();
      await waitFor(() => expect(mocks.create).toHaveBeenCalledTimes(2));
      expect(mocks.createSignIn).toHaveBeenCalledTimes(1);
      expect(mocks.attach).not.toHaveBeenCalled();

      fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
      expect(mocks.deleteSignIn).toHaveBeenCalledWith({ id: "new-sign-in" });
      expect(mocks.deleteSignIn).not.toHaveBeenCalledWith({
        id: "stored-sign-in",
      });
    });

    it("asks for a secret when a method that sends one has none to copy", () => {
      setup();
      renderSheet();
      startFromExisting();
      expandClientSettings();
      const submit = () =>
        screen.getByRole("button", { name: "Add credential" });
      expect(submit().hasAttribute("disabled")).toBe(false);

      fireEvent.change(screen.getByPlaceholderText("client_abc123"), {
        target: { value: "another-app" },
      });

      expect(submit().hasAttribute("disabled")).toBe(true);
      expect(screen.getByText(/Enter the client secret/)).toBeTruthy();
    });

    it("creates nothing when the sign-in cannot be made", async () => {
      setup();
      mocks.createSignIn.mockRejectedValue(new Error("template refused"));
      renderSheet();
      startFromExisting();

      add();
      await waitFor(() => expect(mocks.createSignIn).toHaveBeenCalled());
      await waitFor(() =>
        expect(
          screen
            .getByRole("button", { name: "Add credential" })
            .hasAttribute("disabled"),
        ).toBe(false),
      );
      expect(mocks.create).not.toHaveBeenCalled();
      expect(mocks.attach).not.toHaveBeenCalled();
      expect(mocks.deleteSignIn).not.toHaveBeenCalled();
    });

    it("sets up a sign-in from scratch with a chosen authorization server", async () => {
      setup();
      mocks.registrations = [];
      mocks.pickableIssuers = [
        {
          id: "github",
          slug: "github",
          name: "GitHub",
          issuer: "https://github.com",
          projectId: "project-1",
          organizationId: "org-1",
          scopesSupported: ["repo", "read:user"],
        },
      ];
      renderSheet();
      fireEvent.click(
        screen.getByRole("radio", { name: /^Each person's own account/ }),
      );
      expect(
        screen
          .getByRole("radio", { name: /^New from scratch/ })
          .getAttribute("aria-checked"),
      ).toBe("true");
      fireEvent.change(screen.getByLabelText("Name (required)"), {
        target: { value: "GitHub accounts" },
      });
      expect(
        screen
          .getByRole("button", { name: "Add credential" })
          .hasAttribute("disabled"),
      ).toBe(true);

      fireEvent.click(screen.getByText("Choose an Authorization Server…"));
      fireEvent.click(screen.getByRole("option", { name: /GitHub/ }));
      fireEvent.change(screen.getByPlaceholderText("client_abc123"), {
        target: { value: "gh-app" },
      });
      expect(
        screen.queryByRole("button", { name: /^Client settings/ }),
      ).toBeNull();
      fireEvent.click(screen.getByText("Discovered at sign-in"));
      fireEvent.click(screen.getByRole("option", { name: /read:user/ }));
      add();

      await waitFor(() => expect(mocks.create).toHaveBeenCalled());
      expect(mocks.createSignIn).toHaveBeenCalledWith({
        createRemoteSessionClientForm: expect.objectContaining({
          remoteSessionIssuerId: "github",
          clientId: "gh-app",
          scope: ["read:user"],
        }),
      });
      expect(
        mocks.createSignIn.mock.calls[0]![0].createRemoteSessionClientForm,
      ).not.toHaveProperty("templateClientId");
    });
  });

  describe("the authorization server the server advertises", () => {
    const linear = {
      id: "linear",
      issuer: "https://mcp.linear.app/",
      name: "Linear",
      authorizationEndpoint: "https://mcp.linear.app/authorize",
      tokenEndpoint: "https://mcp.linear.app/token",
      clientIdMetadataDocumentSupported: true,
    };
    const advertise = (issuer: string) =>
      mocks.discover.mockResolvedValue({
        available: true,
        metadata: { authorizationServers: [issuer] },
      });
    const choosePersonal = () => {
      fireEvent.click(
        screen.getByRole("radio", { name: /^Each person's own account/ }),
      );
      fireEvent.change(screen.getByLabelText("Name (required)"), {
        target: { value: "Linear for engineering" },
      });
    };

    it("preselects it when the project already has it", async () => {
      mocks.clientPages = [];
      mocks.pickableIssuers = [linear];
      advertise(linear.issuer);
      mocks.getIssuer.mockResolvedValue(linear);
      renderSheet();
      choosePersonal();

      expect(
        await screen.findByText("Detected from this server."),
      ).toBeTruthy();
      expect(screen.getByText("Linear — https://mcp.linear.app/")).toBeTruthy();
      expect(mocks.fetchMetadata).not.toHaveBeenCalled();
    });

    it("prefers DCR over CIMD when the detected issuer is Airtable", async () => {
      const airtable = {
        id: "airtable",
        issuer: "https://airtable.com/oauth2/v1",
        name: "Airtable",
        authorizationEndpoint: "https://airtable.com/oauth2/v1/authorize",
        tokenEndpoint: "https://airtable.com/oauth2/v1/token",
        registrationEndpoint: "https://airtable.com/oauth2/v1/register",
        clientIdMetadataDocumentSupported: true,
      };
      mocks.clientPages = [];
      mocks.pickableIssuers = [airtable];
      advertise(airtable.issuer);
      mocks.getIssuer.mockResolvedValue(airtable);
      renderSheet();
      choosePersonal();

      expect(
        await screen.findByText("Dynamic Client Registration (DCR)"),
      ).toBeTruthy();
    });

    it.each([false, true])(
      "discovers with draft headers before saving (initial metadata denied: %s)",
      async (denied) => {
        mocks.clientPages = [];
        advertise("https://auth.example.com");
        mocks.getIssuer.mockRejectedValue(
          Object.assign(new Error("not found"), { statusCode: 404 }),
        );
        if (denied)
          mocks.fetchMetadata.mockRejectedValueOnce(new Error("Access denied"));
        mocks.fetchMetadata.mockResolvedValue({
          issuer: "https://auth.example.com",
          authorizationEndpoint: "https://auth.example.com/authorize",
          tokenEndpoint: "https://auth.example.com/token",
          clientIdMetadataDocumentSupported: true,
        });
        mocks.createIssuer.mockResolvedValue({
          id: "added",
          issuer: "https://auth.example.com",
        });
        mocks.createDocumentSignIn.mockResolvedValue({
          id: "new-sign-in",
          clientId: "https://app.example.com/cimd",
          projectId: "project-1",
        });
        renderSheet();
        choosePersonal();

        const advanced = await screen.findByRole("button", {
          name: "Advanced",
        });
        // Refused discovery opens it; otherwise headers stay folded away.
        expect(advanced.getAttribute("aria-expanded")).toBe(String(denied));
        if (!denied) fireEvent.click(advanced);
        for (const [name, value] of [
          ["CF-Access-Client-Id", "service-id"],
          ["CF-Access-Client-Secret", "service-secret"],
        ] as const) {
          fireEvent.click(screen.getByRole("button", { name: "Add header" }));
          fireEvent.change(screen.getAllByLabelText("Header name").at(-1)!, {
            target: { value: name },
          });
          fireEvent.change(screen.getByLabelText(`Value for ${name}`), {
            target: { value },
          });
        }
        expect(
          screen.getByText(/To discover https:\/\/auth.example.com/),
        ).toBeTruthy();
        expect(mocks.fetchMetadata).toHaveBeenCalledOnce();
        fireEvent.click(
          screen.getByRole("button", { name: "Discover with headers" }),
        );
        expect(
          await screen.findByText(
            /Example isn't set up yet, so it's added to Authorization Servers when you save/,
          ),
        ).toBeTruthy();
        expect(mocks.fetchMetadata).toHaveBeenLastCalledWith(
          {
            fetchIssuerMetadataRequestBody: {
              issuer: "https://auth.example.com",
              staticHeaders: {
                "CF-Access-Client-Id": "service-id",
                "CF-Access-Client-Secret": "service-secret",
              },
            },
          },
          undefined,
          undefined,
        );
        fireEvent.click(screen.getByRole("button", { name: "Add credential" }));

        await waitFor(() => expect(mocks.createIssuer).toHaveBeenCalledOnce());
        expect(
          mocks.createIssuer.mock.calls[0]![0]
            .createRemoteSessionIssuerRequestBody,
        ).toMatchObject({
          staticHeaders: {
            "CF-Access-Client-Id": "service-id",
            "CF-Access-Client-Secret": "service-secret",
          },
          issuer: "https://auth.example.com",
          authorizationEndpoint: "https://auth.example.com/authorize",
          tokenEndpoint: "https://auth.example.com/token",
        });
        await waitFor(() =>
          expect(mocks.createDocumentSignIn).toHaveBeenCalledWith({
            createCimdForm: { remoteSessionIssuerId: "added" },
          }),
        );
      },
    );

    it("refuses metadata that names a different issuer", async () => {
      mocks.clientPages = [];
      advertise("https://auth.example.com");
      mocks.getIssuer.mockRejectedValue(
        Object.assign(new Error("not found"), { statusCode: 404 }),
      );
      mocks.fetchMetadata.mockResolvedValue({
        issuer: "https://other.example.com",
        authorizationEndpoint: "https://other.example.com/authorize",
        tokenEndpoint: "https://other.example.com/token",
      });
      renderSheet();
      choosePersonal();

      await waitFor(() => expect(mocks.fetchMetadata).toHaveBeenCalled());
      expect(screen.queryByText(/Detected from this server/)).toBeNull();
      expect(screen.getByText(/Not listed\? Add it in/)).toBeTruthy();
    });

    it.each([
      [
        "advertises no metadata",
        () => mocks.discover.mockResolvedValue({ available: false }),
      ],
      [
        "cannot be checked",
        () => mocks.discover.mockRejectedValue(new Error("unreachable")),
      ],
    ])("keeps the picker when the server %s", async (_, setUp) => {
      mocks.clientPages = [];
      setUp();
      renderSheet();
      choosePersonal();

      await waitFor(() => expect(mocks.discover).toHaveBeenCalled());
      expect(screen.queryByText(/Detected from this server/)).toBeNull();
      expect(await screen.findByText(/Not listed\? Add it in/)).toBeTruthy();
    });

    it("uses a later advertised authorization server when the first cannot be used", async () => {
      mocks.clientPages = [];
      mocks.pickableIssuers = [linear];
      mocks.discover.mockResolvedValue({
        available: true,
        metadata: {
          authorizationServers: [
            "",
            "https://broken.example.com",
            linear.issuer,
          ],
        },
      });
      mocks.getIssuer.mockImplementation(({ issuer }: { issuer: string }) =>
        issuer === linear.issuer
          ? Promise.resolve(linear)
          : Promise.reject(
              Object.assign(new Error("not found"), { statusCode: 404 }),
            ),
      );
      mocks.fetchMetadata.mockRejectedValue(new Error("unreachable"));
      renderSheet();
      choosePersonal();

      expect(
        await screen.findByText("Detected from this server."),
      ).toBeTruthy();
      expect(screen.getByText("Linear — https://mcp.linear.app/")).toBeTruthy();
    });

    it("keeps the added authorization server in use when a later step fails", async () => {
      mocks.clientPages = [];
      advertise("https://auth.example.com");
      mocks.getIssuer.mockRejectedValue(
        Object.assign(new Error("not found"), { statusCode: 404 }),
      );
      mocks.fetchMetadata.mockResolvedValue({
        issuer: "https://auth.example.com",
        authorizationEndpoint: "https://auth.example.com/authorize",
        tokenEndpoint: "https://auth.example.com/token",
        clientIdMetadataDocumentSupported: true,
      });
      mocks.createIssuer.mockResolvedValue({
        id: "added",
        issuer: "https://auth.example.com",
      });
      mocks.createDocumentSignIn.mockRejectedValue(new Error("upstream down"));
      renderSheet();
      choosePersonal();

      await screen.findByText(
        /Example isn't set up yet, so it's added to Authorization Servers when you save/,
      );
      fireEvent.click(screen.getByRole("button", { name: "Add credential" }));

      await waitFor(() =>
        expect(mocks.createDocumentSignIn).toHaveBeenCalled(),
      );
      expect(screen.queryByText("Use it instead")).toBeNull();
    });

    it("names the credential after the detected service when no name was typed", async () => {
      mocks.clientPages = [];
      mocks.pickableIssuers = [linear];
      advertise(linear.issuer);
      mocks.getIssuer.mockResolvedValue(linear);
      renderSheet();
      fireEvent.click(
        screen.getByRole("radio", { name: /^Each person's own account/ }),
      );

      await waitFor(() =>
        expect(
          (screen.getByLabelText("Name (required)") as HTMLInputElement).value,
        ).toBe("Linear"),
      );
    });
  });
});
