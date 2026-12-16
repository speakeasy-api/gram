import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import {
  onlineManager,
  QueryClient,
  QueryClientProvider,
} from "@tanstack/react-query";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { queryKeyOrganizationUserSessionIssuer } from "@gram/client/react-query/organizationUserSessionIssuer.js";
import { queryKeyUserSessionIssuer } from "@gram/client/react-query/userSessionIssuer.js";
import {
  AllowedRedirectHostsSection,
  ProviderRedirectHostsSection,
} from "./AllowedRedirectHostsSection";
import { ClientAccessSection } from "./ClientAccessSection";
import { SessionLengthSection } from "./SessionLengthSection";

const mutations = vi.hoisted(() => ({
  organization: vi.fn(),
  organizationOptions: vi.fn(),
  inventory: vi.fn(),
  project: vi.fn(),
  disabled: false,
  organizationError: null as Error | null,
}));

const sessionLengthAccess = vi.hoisted(() => ({
  canChange: true,
  resolved: true,
}));
vi.mock("@/components/sessions/useSessionLengthAccess", () => ({
  useSessionLengthAccess: () => sessionLengthAccess,
}));

const mcpServers = vi.hoisted(() => ({
  query: {
    data: undefined as
      | { pages: { result: { items: { id: string }[] } }[] }
      | undefined,
    hasNextPage: false,
  },
}));
vi.mock(
  import("@gram/client/react-query/organizationUserSessionIssuerMcpServers.js"),
  async (original) => ({
    ...(await original()),
    useOrganizationUserSessionIssuerMcpServersInfinite: (() =>
      mcpServers.query) as never,
  }),
);

vi.mock(
  "@gram/client/react-query/updateOrganizationUserSessionIssuer.js",
  () => ({
    useUpdateOrganizationUserSessionIssuerMutation: (options: unknown) => {
      mutations.organizationOptions(options);
      return {
        mutate: mutations.organization,
        isPending: false,
        error: mutations.organizationError,
      };
    },
  }),
);
vi.mock(
  import("@gram/client/react-query/organizationUserSessionIssuer.js"),
  async (original) => ({
    ...(await original()),
    useOrganizationUserSessionIssuer: mutations.inventory,
  }),
);
vi.mock("@gram/client/react-query/updateUserSessionIssuer.js", () => ({
  useUpdateUserSessionIssuerMutation: () => ({
    mutate: mutations.project,
    isPending: false,
    error: null,
  }),
}));
vi.mock("@gram/client/react-query/cimdClientPresets.js", () => ({
  useCimdClientPresets: () => ({
    isLoading: false,
    isError: false,
    data: {
      items: [
        {
          displayName: "Zed",
          clientIdMetadataUri: "https://zed.example/client.json",
          enabled: true,
          isPattern: false,
          vendorKey: "zed",
        },
      ],
    },
  }),
}));
vi.mock(
  "@gram/client/react-query/verifyUserSessionIssuerCimdClientURL.js",
  () => ({
    useVerifyUserSessionIssuerCimdClientURLMutation: () => ({
      mutate: vi.fn(),
      isPending: false,
    }),
  }),
);
vi.mock("./useOrganizationClients", () => ({
  useOrganizationClients: () => ({
    items: [],
    isLoading: false,
    isError: false,
    retry: vi.fn(),
    add: vi.fn(),
    adding: false,
    addError: null,
    clearAddError: vi.fn(),
    remove: vi.fn(),
    removing: false,
  }),
}));
vi.mock("@/components/sessions/useCanManageIssuerClients", () => ({
  useIssuerClientManagement: () => ({ canManage: true, resolved: true }),
}));
vi.mock("@/components/sessions/RegisterClientAction", () => ({
  RegisterClientAction: () => (
    <button type="button">Register OAuth client</button>
  ),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
  }: {
    children: ReactNode | ((state: { disabled: boolean }) => ReactNode);
  }) =>
    typeof children === "function"
      ? children({ disabled: mutations.disabled })
      : children,
}));

afterEach(() => {
  cleanup();
  onlineManager.setOnline(true);
  mutations.organization.mockReset();
  mutations.organizationOptions.mockReset();
  mutations.inventory.mockReset();
  mutations.project.mockReset();
  mutations.disabled = false;
  mutations.organizationError = null;
  sessionLengthAccess.canChange = true;
  sessionLengthAccess.resolved = true;
  mcpServers.query = { data: undefined, hasNextPage: false };
});

function issuer(
  projectId: string,
  mode: UserSessionIssuer["clientIdMetadataAdmissionMode"] = "open",
  selfRegistration: UserSessionIssuer["dynamicClientRegistrationAdmissionMode"] = "enabled",
): UserSessionIssuer {
  return {
    id: "usi_1",
    slug: "linear",
    updatedAt: new Date(10),
    allowedRedirectHosts: [],
    authnChallengeMode: "interactive",
    authorizationServerMode: "endpoint",
    createdAt: new Date(0),
    issuerUrlPinned: false,
    organizationId: "org_test",
    useAuthenticationHost: false,
    projectId,
    projectName: projectId ? "Default" : "",
    sessionDurationHours: 24 * 14,
    clientIdMetadataAdmissionMode: mode,
    dynamicClientRegistrationAdmissionMode: selfRegistration,
  };
}

function clientAccessRadios(): HTMLElement[] {
  return within(
    screen.getByRole("radiogroup", { name: "Client access" }),
  ).getAllByRole("radio");
}

function show(node: ReactNode, client = new QueryClient()) {
  return render(node, {
    wrapper: ({ children }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
}

/** The sentence's word for a limit, which opens its editor. */
function word(label: "Inactivity timeout" | "Maximum session length") {
  return screen.getByRole("button", { name: new RegExp(`^${label}: `) });
}

/** Opens a limit's editor and returns it. */
function openEditor(label: "Inactivity timeout" | "Maximum session length") {
  fireEvent.click(word(label));
  return within(screen.getByRole("dialog", { name: label }));
}

function amountInput(editor: ReturnType<typeof openEditor>): HTMLInputElement {
  return editor.getByRole("textbox", { name: "Amount" }) as HTMLInputElement;
}

function saveButton(): HTMLButtonElement {
  return screen.getByRole("button", { name: "Save" }) as HTMLButtonElement;
}

it("reads the saved lifetime as one sentence", () => {
  show(
    <SessionLengthSection
      issuer={{ ...issuer(""), sessionInactivityTimeoutSeconds: 14 * 86400 }}
    />,
  );
  expect(word("Inactivity timeout").textContent).toBe("2 weeks");
  expect(word("Maximum session length").textContent).toBe("2 weeks");
  expect(saveButton().disabled).toBe(true);
});

it("offers no way to remove the maximum", () => {
  show(<SessionLengthSection issuer={issuer("")} />);
  const editor = openEditor("Maximum session length");
  expect(editor.queryByRole("button", { name: "No limit" })).toBeNull();
});

it("saves a preset maximum on its own through the organization for an organization-wide provider", () => {
  show(<SessionLengthSection issuer={issuer("")} editableProjectId="p_a" />);
  const editor = openEditor("Maximum session length");
  fireEvent.click(editor.getByRole("button", { name: "90 days" }));
  expect(word("Maximum session length").textContent).toBe("90 days");
  fireEvent.click(saveButton());
  expect(mutations.organization).toHaveBeenCalledWith({
    request: {
      updateOrganizationUserSessionIssuerForm: {
        id: "usi_1",
        sessionDurationHours: 90 * 24,
      },
    },
  });
});

it("sends both limits together through the project for its own MCP sign-in", () => {
  show(<SessionLengthSection issuer={issuer("p_a")} editableProjectId="p_a" />);
  // A timeout that was never set starts in weeks.
  fireEvent.change(amountInput(openEditor("Inactivity timeout")), {
    target: { value: "3" },
  });
  fireEvent.change(amountInput(openEditor("Maximum session length")), {
    target: { value: "4" },
  });
  fireEvent.click(saveButton());
  expect(mutations.project).toHaveBeenCalledWith({
    request: {
      updateUserSessionIssuerForm: {
        id: "usi_1",
        sessionInactivityTimeoutSeconds: 3 * 7 * 86400,
        sessionDurationHours: 4 * 24 * 7,
      },
    },
  });
  expect(mutations.organization).not.toHaveBeenCalled();
});

it("refuses a timeout under an hour or one that isn't a number", () => {
  show(
    <SessionLengthSection
      issuer={{ ...issuer(""), sessionInactivityTimeoutSeconds: 2 * 3600 }}
    />,
  );
  const editor = openEditor("Inactivity timeout");
  fireEvent.change(amountInput(editor), { target: { value: "0.5" } });
  expect(editor.getByText("Enter at least 1 hour.")).toBeTruthy();
  expect(saveButton().disabled).toBe(true);

  fireEvent.change(amountInput(editor), { target: { value: "2..5" } });
  expect(editor.getByText("Enter a number, such as 12 or 1.5.")).toBeTruthy();
  expect(word("Inactivity timeout").textContent).toBe("…");
  fireEvent.click(saveButton());
  expect(mutations.organization).not.toHaveBeenCalled();
});

it("reads an unset timeout as not set and leaves it unset when saving the maximum", () => {
  show(<SessionLengthSection issuer={issuer("")} />);
  expect(word("Inactivity timeout").textContent).toBe("not set");
  fireEvent.change(amountInput(openEditor("Maximum session length")), {
    target: { value: "3" },
  });
  fireEvent.click(saveButton());
  expect(mutations.organization).toHaveBeenCalledWith({
    request: {
      updateOrganizationUserSessionIssuerForm: {
        id: "usi_1",
        sessionDurationHours: 3 * 24 * 7,
      },
    },
  });
});

it("keeps a saved session lifetime in detail caches when the refetch fails", async () => {
  const refetch = vi.fn().mockRejectedValue(new Error("refetch failed"));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, queryFn: refetch } },
  });
  const value = issuer("");
  const key = queryKeyOrganizationUserSessionIssuer({ id: value.id });
  client.setQueryData(key, value);
  show(<SessionLengthSection issuer={value} />, client);
  fireEvent.click(
    openEditor("Inactivity timeout").getByRole("button", { name: "1 week" }),
  );
  fireEvent.click(saveButton());
  const options = mutations.organizationOptions.mock.lastCall?.[0] as {
    onSuccess: (updated: UserSessionIssuer) => Promise<void>;
  };
  const updated = {
    ...value,
    sessionInactivityTimeoutSeconds: 7 * 86400,
    updatedAt: new Date(20),
  };
  await act(() => options.onSuccess(updated));
  expect(client.getQueryData(key)).toEqual(updated);
});

it("keeps an unsaved edit when the saved lifetime changes underneath it", () => {
  const before = { ...issuer(""), sessionInactivityTimeoutSeconds: 86400 };
  const { rerender } = show(<SessionLengthSection issuer={before} />);
  fireEvent.change(amountInput(openEditor("Maximum session length")), {
    target: { value: "5" },
  });
  rerender(
    <SessionLengthSection
      issuer={{ ...before, sessionInactivityTimeoutSeconds: 3 * 86400 }}
    />,
  );
  expect(word("Maximum session length").textContent).toBe("5 weeks");
});

it("follows another admin's change when nothing was edited", () => {
  const before = { ...issuer(""), sessionInactivityTimeoutSeconds: 86400 };
  const { rerender } = show(<SessionLengthSection issuer={before} />);
  rerender(
    <SessionLengthSection
      issuer={{ ...before, sessionInactivityTimeoutSeconds: 3 * 86400 }}
    />,
  );
  expect(word("Inactivity timeout").textContent).toBe("3 days");
});

it("disables Save once the saved value matches the edit", () => {
  const before = issuer("");
  const { rerender } = show(<SessionLengthSection issuer={before} />);
  fireEvent.click(
    openEditor("Inactivity timeout").getByRole("button", { name: "1 week" }),
  );
  expect(saveButton().disabled).toBe(false);
  rerender(
    <SessionLengthSection
      issuer={{ ...before, sessionInactivityTimeoutSeconds: 7 * 86400 }}
    />,
  );
  expect(saveButton().disabled).toBe(true);
});

it("shows a project's own lifetime as plain text to a member without org:admin", () => {
  sessionLengthAccess.canChange = false;
  show(
    <SessionLengthSection
      issuer={{ ...issuer("p_a"), sessionInactivityTimeoutSeconds: 86400 }}
      editableProjectId="p_a"
    />,
  );
  expect(
    screen.getByText(
      (_, element) =>
        element?.tagName === "P" &&
        element.textContent ===
          "After 1 day inactive and a maximum of 2 weeks.",
    ),
  ).toBeTruthy();
  expect(screen.queryByRole("button")).toBeNull();
});

it("shows another project's lifetime as plain text", () => {
  show(<SessionLengthSection issuer={issuer("p_b")} editableProjectId="p_a" />);
  expect(screen.queryByRole("button")).toBeNull();
});

it("offers Known clients and Any client only, and warns before narrowing to known clients", () => {
  show(<ClientAccessSection issuer={issuer("p_a")} editableProjectId="p_a" />);
  expect(clientAccessRadios()).toHaveLength(2);
  expect(screen.queryByText(/can't sign in again/)).toBeNull();

  fireEvent.click(screen.getByLabelText("Known clients"));
  expect(screen.getByText(/can't sign in again/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "See all" }));
  expect(
    within(
      screen.getByRole("list", { name: "Allowed by Speakeasy" }),
    ).getByText("Zed"),
  ).toBeTruthy();
  fireEvent.keyDown(document.activeElement ?? document.body, { key: "Escape" });
  expect(screen.getByRole("button", { name: "Add" })).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  expect(mutations.project).toHaveBeenCalledWith({
    request: {
      updateUserSessionIssuerForm: {
        id: "usi_1",
        clientIdMetadataAdmissionMode: "presets",
      },
    },
  });
});

it("selects neither option for a provider that refuses client documents", () => {
  show(
    <ClientAccessSection
      issuer={issuer("p_a", "disabled")}
      editableProjectId="p_a"
    />,
  );
  for (const radio of clientAccessRadios()) {
    expect(radio.getAttribute("data-state")).toBe("unchecked");
  }
  expect(screen.getByText(/each one has to register itself/)).toBeTruthy();
});

it("shows another project's provider read-only and says where to change it", () => {
  show(<ClientAccessSection issuer={issuer("p_b", "presets")} />);
  expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Add" })).toBeNull();
  expect(
    screen.getByText(
      "Change this on the MCP Sign-in page of the Default project.",
    ),
  ).toBeTruthy();
});

const registeredClients = [
  {
    id: "1",
    name: "Client A",
    source: "dcr",
    hosts: ["a.example.com", "b.example.com"],
    hasUnsupportedRedirect: true,
  },
  {
    id: "2",
    name: "Client B",
    source: "cimd",
    hosts: ["a.example.com"],
    hasUnsupportedRedirect: false,
  },
  {
    id: "3",
    name: "Client C",
    source: "registered",
    hosts: ["b.example.com"],
    hasUnsupportedRedirect: false,
  },
];

it("lets each settings layout own the redirect hosts anchor", () => {
  const anchorId = "allowed-redirect-hosts";
  show(
    <section id={anchorId}>
      <AllowedRedirectHostsSection issuer={issuer("")} />
    </section>,
  );
  expect(document.querySelectorAll(`#${anchorId}`)).toHaveLength(1);

  cleanup();
  show(<AllowedRedirectHostsSection issuer={issuer("")} anchorId={anchorId} />);
  expect(document.querySelectorAll(`#${anchorId}`)).toHaveLength(1);
});

it("selects distinct registered hosts, reports affected clients and sends only explicitly reviewed hosts", () => {
  show(
    <AllowedRedirectHostsSection
      issuer={issuer("p_a")}
      editableProjectId="p_a"
      registeredClients={registeredClients}
    />,
  );
  const table = within(screen.getByRole("table"));
  expect(table.getAllByRole("row")).toHaveLength(3);
  expect(table.getAllByText("DCR")).toHaveLength(2);
  expect(table.getByText("CIMD")).toBeTruthy();
  expect(table.getByText("Registered")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Restrict hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  const a = dialog.getByRole("checkbox", {
    name: "a.example.com",
    checked: true,
  });
  expect(
    dialog.getByRole("checkbox", { name: "b.example.com", checked: true }),
  ).toBeTruthy();
  expect(
    dialog.getByText("1 registered client has a blocked redirect"),
  ).toBeTruthy();
  expect(dialog.queryByText(/publish a metadata document/)).toBeNull();
  fireEvent.click(a);
  expect(dialog.getByText(/publish a metadata document/)).toBeTruthy();
  expect(
    dialog.getByText("These callback hosts are outside the list."),
  ).toBeTruthy();
  expect(dialog.queryByText(/registered a redirect URI/)).toBeNull();
  expect(dialog.getByText("1 of 2 selected").getAttribute("role")).toBe(
    "status",
  );
  expect(
    dialog
      .getByText(
        "1 registered client has no callback on the list; 1 registered client has a blocked redirect",
      )
      .getAttribute("role"),
  ).toBeNull();
  const field = dialog.getByRole("textbox", { name: "Add a host" });
  fireEvent.change(field, { target: { value: "*.example.com" } });
  fireEvent.click(dialog.getByRole("button", { name: "Add" }));
  expect(field.getAttribute("aria-invalid")).toBe("true");
  fireEvent.change(field, {
    target: { value: "https://New.Example.com:8443/callback" },
  });
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  expect(
    dialog.getByText("Add this host or clear the field first."),
  ).toBeTruthy();
  fireEvent.click(dialog.getByRole("button", { name: "Add" }));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  expect(document.activeElement).toBe(
    dialog.getByRole("heading", { name: "What changes" }),
  );
  expect(dialog.getByText(/Changes take effect immediately/)).toBeTruthy();
  expect(dialog.getByText("How matching works")).toBeTruthy();
  expect(
    dialog.getByText(/Dashboard Inspect sign-in also requires/),
  ).toBeTruthy();
  const changes = within(dialog.getByRole("list", { name: "Host changes" }));
  expect(changes.getAllByText("Allow")).toHaveLength(2);
  expect(changes.getByText("Blocked")).toBeTruthy();
  expect(mutations.project).not.toHaveBeenCalled();
  fireEvent.click(dialog.getByRole("button", { name: "Back" }));
  expect(
    dialog.getByRole("checkbox", { name: "new.example.com", checked: true }),
  ).toBeTruthy();
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  fireEvent.click(
    dialog.getByRole("button", {
      name: "Turn on restriction",
      description:
        /registered client has no callback on the list.*Dashboard Inspect sign-in is blocked/,
    }),
  );
  expect(mutations.project).toHaveBeenCalledExactlyOnceWith({
    request: {
      updateUserSessionIssuerForm: {
        id: "usi_1",
        allowedRedirectHosts: ["b.example.com", "new.example.com"],
      },
    },
  });
  expect(mutations.organization).not.toHaveBeenCalled();
});

it("prevents empty and unchanged edits and distinguishes changes from already blocked hosts", () => {
  show(
    <AllowedRedirectHostsSection
      issuer={{
        ...issuer(""),
        allowedRedirectHosts: ["a.example.com", "custom.example.com"],
      }}
      registeredClients={registeredClients}
    />,
  );
  const table = within(screen.getByRole("table"));
  expect(table.getByRole("columnheader", { name: "Status" })).toBeTruthy();
  const blockedRow = table.getByRole("row", { name: /b\.example\.com/ });
  expect(within(blockedRow).getByText("Blocked")).toBeTruthy();
  expect(table.getAllByText("Allowed")).toHaveLength(2);
  expect(
    screen.getByText(
      "1 registered client has no callback on the list; 1 registered client has a blocked redirect",
    ),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Edit hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  expect(
    dialog.getByRole<HTMLButtonElement>("button", { name: "Save changes" })
      .disabled,
  ).toBe(true);
  fireEvent.click(dialog.getByRole("button", { name: "Back" }));
  fireEvent.click(dialog.getByRole("checkbox", { name: "a.example.com" }));
  fireEvent.click(
    dialog.getByRole("button", { name: "Remove custom.example.com" }),
  );
  expect(
    dialog.getByRole<HTMLButtonElement>("button", { name: "Review" }).disabled,
  ).toBe(true);
  fireEvent.click(dialog.getByRole("checkbox", { name: "b.example.com" }));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  const changes = within(dialog.getByRole("list", { name: "Host changes" }));
  expect(changes.getAllByText("Removed")).toHaveLength(2);
  expect(changes.getByText("Added")).toBeTruthy();
  fireEvent.click(dialog.getByRole("button", { name: "Save changes" }));
  expect(mutations.organization).toHaveBeenCalledExactlyOnceWith({
    request: {
      updateOrganizationUserSessionIssuerForm: {
        id: "usi_1",
        allowedRedirectHosts: ["b.example.com"],
      },
    },
  });
});

it("tells administrators what must change before a blocked client signs in again", () => {
  const { unmount } = show(
    <AllowedRedirectHostsSection
      issuer={{
        ...issuer(""),
        allowedRedirectHosts: ["a.example.com", "custom.example.com"],
      }}
      registeredClients={registeredClients}
    />,
  );
  expect(
    screen.getByText(
      /This list only checks callback hosts: a client that already has a callback on an allowed host can use it, and any other client needs one. A new registration must list only allowed callbacks/,
    ),
  ).toBeTruthy();
  expect(screen.queryByText(/ask the clients to register again/)).toBeNull();
  // The test dashboard runs on localhost, which the saved list excludes.
  expect(
    screen.getByText(/Dashboard Inspect uses this dashboard’s host/),
  ).toBeTruthy();
  unmount();

  show(
    <AllowedRedirectHostsSection
      issuer={{
        ...issuer(""),
        allowedRedirectHosts: ["a.example.com", "localhost"],
      }}
      registeredClients={registeredClients}
    />,
  );
  expect(
    screen.queryByText(/Dashboard Inspect uses this dashboard’s host/),
  ).toBeNull();
});

it("warns about Dashboard Inspect when the saved list excludes this dashboard even with no registration impact", () => {
  const { unmount } = show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["a.example.com"] }}
      registeredClients={[]}
    />,
  );
  // The test dashboard runs on localhost, which the saved list excludes.
  expect(screen.getByText("Dashboard Inspect sign-in is blocked")).toBeTruthy();
  unmount();

  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["localhost"] }}
      registeredClients={[]}
    />,
  );
  expect(screen.queryByText("Dashboard Inspect sign-in is blocked")).toBeNull();
});

it("tells administrators how to recover from unsupported callbacks under a saved restriction", () => {
  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["a.example.com"] }}
      registeredClients={[
        {
          id: "1",
          name: "Native App",
          source: "dcr",
          hosts: ["a.example.com"],
          hasUnsupportedRedirect: true,
        },
      ]}
    />,
  );
  expect(
    screen.getByText(/These redirects are blocked: Native App/),
  ).toBeTruthy();
  expect(
    screen.getByText(
      /Adding a host can’t make these redirects match. To keep the restriction on, each of these clients needs an HTTP or HTTPS callback on an allowed host/,
    ),
  ).toBeTruthy();
  expect(
    screen.queryByText(/Some redirects use hosts outside the list/),
  ).toBeNull();
});

it("describes the Off state and Turn off without promising every registered host works", () => {
  show(
    <AllowedRedirectHostsSection
      issuer={issuer("")}
      registeredClients={registeredClients}
    />,
  );
  expect(screen.getByText("Not restricted")).toBeTruthy();
  expect(screen.queryByText(/any (redirect )?host they register/i)).toBeNull();
  expect(
    screen.getAllByText(/other callback checks still apply/).length,
  ).toBeGreaterThanOrEqual(2);
  cleanup();

  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["old.example.com"] }}
      registeredClients={[]}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  const dialog = within(screen.getByRole("dialog"));
  expect(dialog.getByText(/other callback checks still apply/)).toBeTruthy();
  expect(dialog.queryByText(/any host/i)).toBeNull();
});

it("only clears redirect hosts when explicitly confirmed", () => {
  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["old.example.com"] }}
      registeredClients={[]}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  fireEvent.click(
    within(screen.getByRole("dialog")).getByRole("button", {
      name: "Keep it on",
    }),
  );
  expect(mutations.organization).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  fireEvent.click(
    within(screen.getByRole("dialog")).getByRole("button", {
      name: "Turn off",
    }),
  );
  expect(mutations.organization).toHaveBeenCalledExactlyOnceWith({
    request: {
      updateOrganizationUserSessionIssuerForm: {
        id: "usi_1",
        allowedRedirectHosts: [],
      },
    },
  });
  expect(mutations.project).not.toHaveBeenCalled();
});

it("keeps a turn-off error out of the host editor", () => {
  mutations.organization.mockImplementation(() => {
    mutations.organizationError = new Error("Could not turn off restriction");
  });
  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer(""), allowedRedirectHosts: ["a.example.com"] }}
      registeredClients={registeredClients}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  const confirmation = within(screen.getByRole("dialog"));
  expect(confirmation.queryByRole("alert")).toBeNull();
  fireEvent.click(confirmation.getByRole("button", { name: "Turn off" }));
  expect(confirmation.getByRole("alert").textContent).toBe(
    "Could not turn off restriction",
  );
  fireEvent.click(confirmation.getByRole("button", { name: "Keep it on" }));
  fireEvent.click(screen.getByRole("button", { name: "Edit hosts" }));
  const editor = within(screen.getByRole("dialog"));
  fireEvent.click(editor.getByRole("checkbox", { name: "b.example.com" }));
  fireEvent.click(editor.getByRole("button", { name: "Review" }));
  expect(editor.queryByRole("alert")).toBeNull();
  mutations.organization.mockImplementation(() => {
    mutations.organizationError = new Error("Could not save hosts");
  });
  fireEvent.click(editor.getByRole("button", { name: "Save changes" }));
  expect(editor.getByRole("alert").textContent).toBe("Could not save hosts");
});

it("does not edit another project's redirect hosts or bypass the write scope", () => {
  const other = show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer("p_b"), allowedRedirectHosts: ["a.example.com"] }}
      editableProjectId="p_a"
      registeredClients={registeredClients}
    />,
  );
  expect(screen.getByText("a.example.com")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Edit hosts" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Turn off" })).toBeNull();
  other.unmount();
  mutations.disabled = true;
  const unrestricted = show(
    <AllowedRedirectHostsSection
      issuer={issuer("")}
      registeredClients={registeredClients}
    />,
  );
  expect(
    screen.getByRole<HTMLButtonElement>("button", { name: "Restrict hosts" })
      .disabled,
  ).toBe(true);
  unrestricted.unmount();
  show(
    <AllowedRedirectHostsSection
      issuer={{ ...issuer("p_a"), allowedRedirectHosts: ["a.example.com"] }}
      editableProjectId="p_a"
      registeredClients={registeredClients}
    />,
  );
  for (const name of ["Edit hosts", "Turn off"]) {
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name }).disabled,
    ).toBe(true);
  }
});

it("explains an unreadable inventory without offering a retry", () => {
  show(<AllowedRedirectHostsSection issuer={issuer("")} />);
  expect(screen.getByRole("status").textContent).toContain(
    "You don’t have access to the complete redirect inventory",
  );
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
});

it("treats unavailable inventory differently from an empty inventory", () => {
  const retry = vi.fn<() => void>();
  const section = show(
    <AllowedRedirectHostsSection issuer={issuer("")} retryInventory={retry} />,
  );
  expect(
    screen.getByRole<HTMLButtonElement>("button", { name: "Restrict hosts" })
      .disabled,
  ).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(retry).toHaveBeenCalledOnce();
  section.unmount();
  show(
    <AllowedRedirectHostsSection issuer={issuer("")} registeredClients={[]} />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Restrict hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  expect(dialog.getByText("No registered redirect hosts yet.")).toBeTruthy();
  expect(
    dialog.getByRole<HTMLButtonElement>("button", { name: "Review" }).disabled,
  ).toBe(true);
});

it("keeps issuer settings available on an initial inventory-only failure", () => {
  const refetch = vi.fn();
  const value = issuer("");
  mutations.inventory.mockReturnValue({
    isError: true,
    isFetching: false,
    refetch,
  });
  show(
    <>
      <SessionLengthSection issuer={value} />
      <ProviderRedirectHostsSection issuer={value} />
    </>,
  );

  expect(screen.getByText("Session lifetime")).toBeTruthy();
  expect(
    screen.getByText(/Couldn’t load registered redirect hosts/),
  ).toBeTruthy();
  expect(mutations.inventory).toHaveBeenCalledWith(
    { id: value.id, includeRegisteredRedirectClients: true },
    undefined,
    { throwOnError: false, retry: false },
  );
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  expect(refetch).toHaveBeenCalledOnce();
});

it("keeps a successful policy update in detail caches without dropping inventory", async () => {
  const refetch = vi.fn().mockRejectedValue(new Error("refetch failed"));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, queryFn: refetch } },
  });
  const value = { ...issuer(""), allowedRedirectHosts: ["a.example.com"] };
  const plain = queryKeyOrganizationUserSessionIssuer({ id: value.id });
  const enriched = queryKeyOrganizationUserSessionIssuer({
    id: value.id,
    includeRegisteredRedirectClients: true,
  });
  const project = queryKeyUserSessionIssuer({ slug: value.slug });
  const otherProjectRead = queryKeyUserSessionIssuer({ id: value.id });
  const otherPolicy = { ...value, allowedRedirectHosts: ["new.example.com"] };
  client.setQueryData(otherProjectRead, value);
  client.setQueryData(plain, value);
  client.setQueryData(enriched, {
    ...value,
    registeredRedirectClients: registeredClients,
  });
  client.setQueryData(project, value);
  show(<AllowedRedirectHostsSection issuer={value} />, client);
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  fireEvent.click(
    within(screen.getByRole("dialog")).getByRole("button", {
      name: "Turn off",
    }),
  );
  client.setQueryData(otherProjectRead, otherPolicy);
  client.setQueryData(otherProjectRead, value);
  const options = mutations.organizationOptions.mock.lastCall?.[0] as {
    onSuccess: (updated: UserSessionIssuer) => Promise<void>;
  };
  const updated = {
    ...value,
    allowedRedirectHosts: [],
  };
  await act(() => options.onSuccess(updated));
  expect(refetch).toHaveBeenCalledTimes(4);
  expect(client.getQueryData(otherProjectRead)).toEqual(value);
  expect(client.getQueryData(plain)).toEqual(updated);
  expect(client.getQueryData(project)).toEqual(updated);
  expect(client.getQueryData(enriched)).toEqual({
    ...updated,
    registeredRedirectClients: registeredClients,
  });
});

it("pauses review and save while refreshed registrations are pending", () => {
  const value = issuer("");
  const view = (loading: boolean, clients = registeredClients) => (
    <AllowedRedirectHostsSection
      issuer={value}
      registeredClients={clients}
      inventoryLoading={loading}
    />
  );
  const section = show(view(false));
  fireEvent.click(screen.getByRole("button", { name: "Restrict hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  expect(dialog.getByText("Dashboard Inspect sign-in is blocked")).toBeTruthy();
  section.rerender(view(true));
  expect(
    dialog.getByRole<HTMLButtonElement>("button", { name: "Review" }).disabled,
  ).toBe(true);
  section.rerender(view(false));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  section.rerender(view(true));
  const save = dialog.getByRole<HTMLButtonElement>("button", {
    name: "Turn on restriction",
  });
  expect(save.disabled).toBe(true);
  fireEvent.click(save);
  expect(mutations.organization).not.toHaveBeenCalled();
  section.rerender(
    view(false, [
      ...registeredClients,
      {
        ...registeredClients[0]!,
        id: "new",
        name: "New client",
        hosts: ["new.example.com"],
      },
    ]),
  );
  expect(
    dialog.getByRole("list", { name: "Blocked redirect hosts" }).textContent,
  ).toContain("New client");
  expect(save.disabled).toBe(false);
});

it("never says a host the refresh discovered was cleared", () => {
  const value = issuer("");
  const supported = registeredClients.filter(
    (client) => !client.hasUnsupportedRedirect,
  );
  const view = (clients: typeof registeredClients) => (
    <AllowedRedirectHostsSection
      issuer={value}
      registeredClients={clients}
      inventoryLoading={false}
    />
  );
  const section = show(view(supported));
  fireEvent.click(screen.getByRole("button", { name: "Restrict hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));
  section.rerender(
    view([
      ...supported,
      {
        ...supported[0]!,
        id: "new",
        name: "New client",
        hosts: ["new.example.com"],
      },
    ]),
  );
  expect(
    dialog.getByRole("list", { name: "Blocked redirect hosts" }).textContent,
  ).toContain("new.example.com");
  expect(
    dialog.getByText("These callback hosts are outside the list."),
  ).toBeTruthy();
  expect(dialog.queryByText(/you cleared/)).toBeNull();
});

it("says a host was cleared only when it was selected when the editor opened", () => {
  const supported = registeredClients.filter(
    (client) => !client.hasUnsupportedRedirect,
  );
  show(
    <AllowedRedirectHostsSection
      issuer={issuer("")}
      registeredClients={[supported[1]!]}
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Restrict hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.change(dialog.getByRole("textbox", { name: "Add a host" }), {
    target: { value: "kept.example.com" },
  });
  fireEvent.click(dialog.getByRole("button", { name: "Add" }));
  fireEvent.click(dialog.getByRole("checkbox", { name: "b.example.com" }));
  expect(
    dialog.getByText("These callback hosts are ones you cleared."),
  ).toBeTruthy();
});

it("keeps the editor draft on inventory retry and blocks it when the saved policy changed", () => {
  const retry = vi.fn();
  const value = { ...issuer(""), allowedRedirectHosts: ["a.example.com"] };
  const view = <ProviderRedirectHostsSection issuer={value} />;
  const initial = {
    ...value,
    updatedAt: new Date(20),
    registeredRedirectClients: registeredClients,
  };
  mutations.inventory.mockReturnValue({ data: initial, dataUpdatedAt: 20 });
  const section = show(view);
  fireEvent.click(screen.getByRole("button", { name: "Edit hosts" }));
  const dialog = within(screen.getByRole("dialog"));
  fireEvent.click(dialog.getByRole("checkbox", { name: "b.example.com" }));
  fireEvent.click(dialog.getByRole("button", { name: "Review" }));

  mutations.inventory.mockReturnValue({
    data: initial,
    dataUpdatedAt: 20,
    isError: true,
    refetch: retry,
  });
  section.rerender(<ProviderRedirectHostsSection issuer={{ ...value }} />);
  const save = dialog.getByRole<HTMLButtonElement>("button", {
    name: "Save changes",
  });
  expect(save.disabled).toBe(true);
  fireEvent.click(dialog.getByRole("button", { name: "Retry inventory" }));
  expect(retry).toHaveBeenCalledOnce();

  mutations.inventory.mockReturnValue({ data: initial, dataUpdatedAt: 30 });
  section.rerender(<ProviderRedirectHostsSection issuer={{ ...value }} />);
  expect(save.disabled).toBe(false);
  expect(
    dialog.getByRole("list", { name: "Host changes" }).textContent,
  ).toContain("b.example.com");

  mutations.inventory.mockReturnValue({
    data: {
      ...initial,
      allowedRedirectHosts: ["a.example.com", "new.example.com"],
      updatedAt: new Date(30),
    },
  });
  section.rerender(<ProviderRedirectHostsSection issuer={{ ...value }} />);
  expect(dialog.getByRole("alert").textContent).toContain(
    "The saved restriction changed",
  );
  expect(save.disabled).toBe(true);
});

it("does not clear redirect hosts during a policy refresh or same-second conflict", () => {
  const value = { ...issuer(""), allowedRedirectHosts: ["a.example.com"] };
  const refetch = vi.fn();
  const view = (refreshing = false) => (
    <ProviderRedirectHostsSection
      issuer={{ ...value }}
      issuerRefreshing={refreshing}
    />
  );
  const initial = { ...value, registeredRedirectClients: registeredClients };
  mutations.inventory.mockReturnValue({ data: initial, refetch });
  const section = show(view());
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  const dialog = within(screen.getByRole("dialog"));
  const confirm = dialog.getByRole<HTMLButtonElement>("button", {
    name: "Turn off",
  });
  section.rerender(view(true));
  expect(confirm.disabled).toBe(true);
  fireEvent.click(confirm);
  expect(mutations.organization).not.toHaveBeenCalled();

  mutations.inventory.mockReturnValue({
    data: {
      ...initial,
      allowedRedirectHosts: ["a.example.com", "new.example.com"],
    },
    refetch,
  });
  section.rerender(view());
  expect(dialog.getByRole("alert").textContent).toContain(
    "The saved redirect policy changed",
  );
  expect(confirm.disabled).toBe(true);
  fireEvent.click(confirm);
  expect(mutations.organization).not.toHaveBeenCalled();
  fireEvent.click(dialog.getByRole("button", { name: "Reload policy" }));
  expect(refetch).toHaveBeenCalledOnce();
});

it("blocks an open Turn off confirmation only when both policy reads fail", () => {
  const value = { ...issuer(""), allowedRedirectHosts: ["a.example.com"] };
  const refetch = vi.fn();
  const inventory = { data: value, refetch };
  mutations.inventory.mockReturnValue(inventory);
  const section = show(<ProviderRedirectHostsSection issuer={value} />);
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  const dialog = within(screen.getByRole("dialog"));
  const confirm = dialog.getByRole<HTMLButtonElement>("button", {
    name: "Turn off",
  });

  mutations.inventory.mockReturnValue({ ...inventory, isError: true });
  section.rerender(<ProviderRedirectHostsSection issuer={{ ...value }} />);
  expect(confirm.disabled).toBe(false);

  section.rerender(
    <ProviderRedirectHostsSection issuer={value} issuerReadFailed />,
  );
  expect(confirm.disabled).toBe(true);
  fireEvent.click(confirm);
  expect(mutations.organization).not.toHaveBeenCalled();
  fireEvent.click(dialog.getByRole("button", { name: "Reload policy" }));
  expect(refetch).toHaveBeenCalledOnce();

  mutations.inventory.mockReturnValue(inventory);
  section.rerender(
    <ProviderRedirectHostsSection issuer={{ ...value }} issuerReadFailed />,
  );
  expect(confirm.disabled).toBe(false);
});

it("does not queue redirect policy writes when inventory refresh is paused", () => {
  const value = { ...issuer(""), allowedRedirectHosts: ["a.example.com"] };
  mutations.inventory.mockReturnValue({
    data: { ...value, registeredRedirectClients: registeredClients },
    fetchStatus: "paused",
  });
  show(<ProviderRedirectHostsSection issuer={value} />);
  for (const name of ["Turn off", "Edit hosts"]) {
    const control = screen.getByRole<HTMLButtonElement>("button", { name });
    expect(control.disabled).toBe(true);
    fireEvent.click(control);
  }
  expect(mutations.organization).not.toHaveBeenCalled();
  expect(mutations.organizationOptions.mock.lastCall?.[0]).toMatchObject({
    networkMode: "always",
    retry: false,
  });
});

it("shows the last confirmed Off state when both reads fail after saving and leaving settings", async () => {
  const refetch = vi.fn().mockRejectedValue(new Error("refetch failed"));
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, queryFn: refetch } },
  });
  const value = { ...issuer(""), allowedRedirectHosts: ["a.example.com"] };
  const plain = queryKeyOrganizationUserSessionIssuer({ id: value.id });
  const enriched = queryKeyOrganizationUserSessionIssuer({
    id: value.id,
    includeRegisteredRedirectClients: true,
  });
  client.setQueryData(plain, value);
  client.setQueryData(enriched, value);
  mutations.inventory.mockReturnValue({ data: value, refetch });
  const section = show(<ProviderRedirectHostsSection issuer={value} />, client);
  fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
  fireEvent.click(
    within(screen.getByRole("dialog")).getByRole("button", {
      name: "Turn off",
    }),
  );
  const options = mutations.organizationOptions.mock.lastCall?.[0] as {
    onSuccess: (updated: UserSessionIssuer) => Promise<void>;
  };

  section.unmount();
  await act(() => options.onSuccess({ ...value, allowedRedirectHosts: [] }));
  const saved = client.getQueryData<UserSessionIssuer>(plain)!;
  expect(saved.allowedRedirectHosts).toEqual([]);
  mutations.inventory.mockReturnValue({
    data: client.getQueryData(enriched),
    isError: true,
    refetch,
  });
  show(
    <ProviderRedirectHostsSection issuer={saved} issuerReadFailed />,
    client,
  );
  expect(screen.getByText("Off")).toBeTruthy();
  expect(screen.getByText(/Last confirmed restriction/)).toBeTruthy();
  expect(
    screen.getByText(/Couldn’t load the saved redirect policy/),
  ).toBeTruthy();
  expect(
    screen.getByRole<HTMLButtonElement>("button", { name: "Restrict hosts" })
      .disabled,
  ).toBe(true);
});

it.each(["paused", "failed", "evicted"])(
  "keeps an unverified policy hidden across settings visits after a %s refresh",
  async (refresh) => {
    const refetch = vi.fn().mockRejectedValue(new Error("refetch failed"));
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, queryFn: refetch } },
    });
    const value = { ...issuer(""), allowedRedirectHosts: ["a.example.com"] };
    const plain = queryKeyOrganizationUserSessionIssuer({ id: value.id });
    client.setQueryData(plain, value);
    const first = show(<AllowedRedirectHostsSection issuer={value} />, client);
    fireEvent.click(screen.getByRole("button", { name: "Turn off" }));
    fireEvent.click(
      within(screen.getByRole("dialog")).getByRole("button", {
        name: "Turn off",
      }),
    );
    // A read with the same wire timestamp landed while the write was pending.
    client.setQueryData(plain, { ...value });
    if (refresh === "paused") onlineManager.setOnline(false);
    const options = mutations.organizationOptions.mock.lastCall?.[0] as {
      onSuccess: (updated: UserSessionIssuer) => Promise<void>;
    };
    await act(() => options.onSuccess({ ...value, allowedRedirectHosts: [] }));
    expect(client.getQueryData(plain)).toEqual(value);
    first.unmount();
    const section = show(
      <AllowedRedirectHostsSection issuer={value} />,
      client,
    );
    expect(
      screen.getByText("Displayed policy could not be verified"),
    ).toBeTruthy();
    expect(screen.queryByText("On")).toBeNull();
    expect(screen.queryByText("a.example.com")).toBeNull();
    expect(
      screen.getByRole<HTMLButtonElement>("button", { name: "Turn off" })
        .disabled,
    ).toBe(true);

    const latest = { ...value, allowedRedirectHosts: ["b.example.com"] };
    refetch.mockResolvedValue(latest);
    await act(async () => {
      onlineManager.setOnline(true);
      if (refresh === "evicted") {
        client.removeQueries({ queryKey: plain });
        await client.fetchQuery({ queryKey: plain });
      } else {
        fireEvent.click(screen.getByRole("button", { name: "Reload policy" }));
      }
    });
    const current = client.getQueryData<UserSessionIssuer>(plain)!;
    expect(current).toEqual(latest);
    section.rerender(<AllowedRedirectHostsSection issuer={current} />);
    expect(
      screen.queryByText("Displayed policy could not be verified"),
    ).toBeNull();
    expect(screen.getByText("b.example.com")).toBeTruthy();
  },
);

it("saves self-registration with the client access section", () => {
  show(<ClientAccessSection issuer={issuer("")} editableProjectId="p_a" />);
  const save = screen.getByRole("button", { name: "Save" });
  expect((save as HTMLButtonElement).disabled).toBe(true);

  fireEvent.click(
    within(
      screen.getByRole("radiogroup", { name: "Self-registration" }),
    ).getByLabelText("Off"),
  );
  fireEvent.click(save);
  expect(mutations.organization).toHaveBeenCalledWith({
    request: {
      updateOrganizationUserSessionIssuerForm: {
        id: "usi_1",
        dynamicClientRegistrationAdmissionMode: "disabled",
      },
    },
  });
});

it("warns as soon as self-registration is turned off on a provider that refuses client documents", () => {
  show(
    <ClientAccessSection
      issuer={issuer("p_a", "disabled")}
      editableProjectId="p_a"
    />,
  );
  expect(screen.queryByText(/can't connect by themselves/)).toBeNull();

  fireEvent.click(
    within(
      screen.getByRole("radiogroup", { name: "Self-registration" }),
    ).getByLabelText("Off"),
  );
  expect(screen.getByText(/can't connect by themselves/)).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Register OAuth client" }),
  ).toBeTruthy();
});

it("does not claim clients register themselves when self-registration is off", () => {
  show(
    <ClientAccessSection
      issuer={issuer("p_a", "disabled", "disabled")}
      editableProjectId="p_a"
    />,
  );
  expect(screen.queryByText(/has to register itself/)).toBeNull();
  expect(screen.getByText(/can't connect by themselves/)).toBeTruthy();
});
