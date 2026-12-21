import type { RemoteSessionClient } from "@gram/client/models/components/remotesessionclient.js";
import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import { CreateRemoteSessionClientFormTokenEndpointAuthMethod as AuthMethod } from "@gram/client/models/components/createremotesessionclientform.js";
import { UpdateRemoteSessionClientFormTokenEndpointAuthAudienceFormat as AuthAudienceFormat } from "@gram/client/models/components/updateremotesessionclientform.js";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { OverviewTab } from "./OverviewTab";

const mutation = vi.hoisted(() => ({
  mutate: vi.fn(),
  mutateAsync: vi.fn(),
  onSuccess: undefined as ((saved: unknown) => Promise<void>) | undefined,
}));
const auth = vi.hoisted(() => ({ isPlatformAdmin: false, isOrgAdmin: true }));

vi.mock("@/lib/authorization-servers/queries/useCustomerManagedKeys", () => ({
  useCustomerManagedKeys: () => ({ entitled: false, isLoading: false }),
}));
vi.mock("@/components/ui/Icon", () => ({
  Icon: ({ name }: { name: string }) => <span>{name}</span>,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("@/contexts/Auth", () => ({
  useIsPlatformAdmin: () => auth.isPlatformAdmin,
  useSession: () => ({ organizationOverride: false }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasAnyScope: (scopes: string[]) =>
      auth.isOrgAdmin || !scopes.includes("org:admin"),
    hasScope: () => auth.isOrgAdmin,
    hasAllScopes: () => auth.isOrgAdmin,
    isLoading: false,
  }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
    scope,
  }: {
    children: ReactNode;
    scope: string | string[];
  }) => (
    <div
      data-required-scope={String(scope)}
      data-allowed={String(auth.isOrgAdmin)}
    >
      {children}
    </div>
  ),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));
vi.mock(
  "@gram/client/react-query/updateOrganizationRemoteSessionClient.js",
  () => ({
    useUpdateOrganizationRemoteSessionClientMutation: (options: {
      onSuccess: (saved: unknown) => Promise<void>;
    }) => {
      // The card also holds a rename mutation whose onSuccess ignores the
      // saved client; keep the form's handler, which reads it.
      if (options.onSuccess.length > 0) mutation.onSuccess = options.onSuccess;
      return {
        mutate: mutation.mutate,
        mutateAsync: mutation.mutateAsync,
        isPending: false,
      };
    },
  }),
);
vi.mock(
  "@gram/client/react-query/organizationRemoteSessionClient.js",
  async (importOriginal) => ({
    ...(await importOriginal<
      typeof import("@gram/client/react-query/organizationRemoteSessionClient.js")
    >()),
    invalidateAllOrganizationRemoteSessionClient: vi.fn(),
  }),
);
vi.mock(
  "@gram/client/react-query/organizationRemoteSessionClients.js",
  async (importOriginal) => ({
    ...(await importOriginal<
      typeof import("@gram/client/react-query/organizationRemoteSessionClients.js")
    >()),
    invalidateAllOrganizationRemoteSessionClients: vi.fn(),
  }),
);
vi.mock(
  "@gram/client/react-query/organizationRemoteSessionClientSessions.js",
  async (importOriginal) => ({
    ...(await importOriginal<
      typeof import("@gram/client/react-query/organizationRemoteSessionClientSessions.js")
    >()),
    invalidateAllOrganizationRemoteSessionClientSessions: vi.fn(),
  }),
);
vi.mock("@/components/sessions/useSessionLengthAccess", () => ({
  SESSION_LIMITS_ADMIN_ONLY: "Only org admins can change these settings.",
  useSessionLengthAccess: () => ({
    canChange: auth.isOrgAdmin,
    resolved: true,
  }),
}));
vi.mock("./useIdentityChainingCheck", () => ({
  useIdentityChainingCheck: () => ({
    pending: false,
    failed: false,
    linked: false,
    retry: vi.fn(),
  }),
}));
vi.mock("./KeySetField", () => ({ KeySetField: () => <div>key set</div> }));
vi.mock("../../clientDialogs", () => ({
  DeleteClientDialog: () => <div>delete dialog</div>,
  RotateClientDialog: () => <div>rotate dialog</div>,
  ChangeClientIdDialog: ({
    newClientId,
    onConfirm,
  }: {
    newClientId: string;
    onConfirm: () => void;
  }) => (
    <button type="button" onClick={onConfirm}>
      Confirm change to {newClientId}
    </button>
  ),
}));
vi.mock(
  "../../../mcp/x/tabs/settings/sections/authentication/IssuerFormFields",
  () => ({
    ClientAssertionAudienceField: ({
      value,
      onChange,
      disabled,
    }: {
      value: AuthAudienceFormat;
      onChange: (value: AuthAudienceFormat) => void;
      disabled?: boolean;
    }) => (
      <select
        aria-label="Client assertion audience"
        value={value}
        disabled={disabled}
        onChange={(event) => onChange(event.target.value as AuthAudienceFormat)}
      >
        <option value={AuthAudienceFormat.Issuer}>Issuer URL (default)</option>
        <option value={AuthAudienceFormat.TokenEndpoint}>
          Token endpoint URL
        </option>
      </select>
    ),
    TokenEndpointAuthMethodField: ({
      value,
      onChange,
      allowPrivateKeyJwt,
      disabled,
    }: {
      value: AuthMethod | "";
      onChange: (method: AuthMethod | "") => void;
      allowPrivateKeyJwt?: boolean;
      disabled?: boolean;
    }) => (
      <select
        aria-label="Authentication method"
        value={value}
        disabled={disabled}
        onChange={(event) => onChange(event.target.value as AuthMethod)}
      >
        <option value={AuthMethod.ClientSecretBasic}>
          client_secret_basic
        </option>
        {(allowPrivateKeyJwt || value === AuthMethod.PrivateKeyJwt) && (
          <option value={AuthMethod.PrivateKeyJwt}>private_key_jwt</option>
        )}
      </select>
    ),
  }),
);

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  auth.isPlatformAdmin = false;
  auth.isOrgAdmin = true;
});

function client(
  method: AuthMethod = AuthMethod.ClientSecretBasic,
  overrides: Partial<RemoteSessionClient> = {},
): RemoteSessionClient {
  return {
    id: "client-1",
    clientId: "upstream-client",
    tokenEndpointAuthMethod: method,
    jsonWebKeySetId: "set-1",
    legacyCallbackUrl: false,
    forwardClientName: false,
    ...overrides,
  } as RemoteSessionClient;
}

function issuer(
  overrides: Partial<RemoteSessionIssuer> = {},
): RemoteSessionIssuer {
  return {
    id: "issuer-1",
    name: "Example IdP",
    issuer: "https://idp.example.com",
    organizationId: "org-1",
    projectId: "",
    authorizationEndpoint: "https://idp.example.com/authorize",
    tokenEndpoint: "https://idp.example.com/token",
    registrationEndpoint: "https://idp.example.com/register",
    clientIdMetadataDocumentSupported: true,
    tokenEndpointAuthMethodsSupported: ["client_secret_basic", "none"],
    scopesSupported: ["openid", "profile"],
    ...overrides,
  } as RemoteSessionIssuer;
}

function renderTab(
  props: {
    client?: RemoteSessionClient;
    issuer?: RemoteSessionIssuer;
    isIssuerLoading?: boolean;
  } = {},
) {
  const ui = (next: typeof props) => (
    <MemoryRouter>
      <OverviewTab
        client={next.client ?? client()}
        issuer={"issuer" in next ? next.issuer : issuer()}
        isIssuerLoading={next.isIssuerLoading ?? false}
        issuerId="issuer-1"
      />
    </MemoryRouter>
  );
  const view = render(ui(props));
  return {
    ...view,
    rerenderWith: (next: typeof props) => view.rerender(ui(next)),
  };
}

function field(label: string): HTMLElement {
  return screen.getByText(label).closest<HTMLElement>("[data-info-field]")!;
}

function lastSaved(): Record<string, unknown> {
  const call = mutation.mutate.mock.lastCall![0] as {
    request: { updateRemoteSessionClientForm: Record<string, unknown> };
  };
  return call.request.updateRemoteSessionClientForm;
}

// A disabled fieldset disables its controls; jsdom does not apply that to
// :disabled, so check it the way the browser does.
function isDisabled(control: Element): boolean {
  return (
    (control as HTMLInputElement).disabled ||
    control.closest("fieldset")?.disabled === true
  );
}

function save() {
  fireEvent.click(screen.getByRole("button", { name: "Save changes" }));
}

function scopesField(): HTMLElement {
  return screen.getByRole("combobox", { name: "Scopes" });
}

function openScopes() {
  fireEvent.click(screen.getByText("Discovered at sign-in"));
}

describe("client overview authorization server card", () => {
  it("shows the issuer's metadata and links to its page", () => {
    renderTab();

    const link = screen.getByRole("link", {
      name: "View authorization server",
    });
    expect(link.getAttribute("href")).toBe(
      "/org/projects/project/remote-identity-providers/issuer-1/overview",
    );
    expect(screen.getByText("Example IdP")).toBeTruthy();
    expect(
      screen.getAllByText("https://idp.example.com").length,
    ).toBeGreaterThan(0);
    expect(field("Authorization endpoint").textContent).toContain(
      "https://idp.example.com/authorize",
    );
    expect(field("Token endpoint").textContent).toContain(
      "https://idp.example.com/token",
    );
    expect(field("Registration endpoint").textContent).toContain(
      "https://idp.example.com/register",
    );
    expect(field("Registration methods").textContent).toContain(
      "Dynamic client registration, Client ID metadata document",
    );
    expect(field("Token endpoint").textContent).toContain(
      "client_secret_basicnone",
    );
    expect(
      within(field("Scopes supported"))
        .getAllByRole("listitem")
        .map((item) => item.textContent),
    ).toEqual(["openid", "profile"]);
  });

  it("lets people select the auth method and scope values", () => {
    renderTab();

    for (const [label, value] of [
      ["Token endpoint", "client_secret_basic"],
      ["Scopes supported", "openid"],
    ] as const) {
      const badge = within(field(label)).getByText(value).parentElement!;
      expect(badge.classList.contains("select-text")).toBe(true);
      expect(badge.classList.contains("select-none")).toBe(false);
    }
  });

  it("reads none advertised when the issuer offers no registration", () => {
    renderTab({
      issuer: issuer({
        registrationEndpoint: undefined,
        clientIdMetadataDocumentSupported: false,
      }),
    });

    expect(field("Registration methods").textContent).toContain(
      "None advertised",
    );
    expect(field("Registration endpoint").textContent).toContain("—");
  });

  it("omits the card when the issuer failed to load", () => {
    const { container } = renderTab({ issuer: undefined });

    expect(screen.queryByText("View authorization server")).toBeNull();
    expect(container.querySelector(".skeleton")).toBeNull();
    expect(screen.getByTitle("Rename client")).toBeTruthy();
  });

  it("keeps the card while the issuer loads", () => {
    const { container } = renderTab({
      issuer: undefined,
      isIssuerLoading: true,
    });

    // The card holds its place with a skeleton until the issuer arrives.
    expect(screen.queryByText("View authorization server")).toBeNull();
    expect(container.querySelector(".skeleton")).not.toBeNull();
    expect(screen.getByTitle("Rename client")).toBeTruthy();
  });
});

describe("client overview scope picker", () => {
  it("offers the issuer's scopes and saves the selection as an array", () => {
    renderTab();

    openScopes();
    expect(screen.getByRole("option", { name: /openid/ })).toBeTruthy();
    expect(screen.getByRole("option", { name: /profile/ })).toBeTruthy();
    fireEvent.click(screen.getByRole("option", { name: /openid/ }));
    save();

    expect(lastSaved().scope).toEqual(["openid"]);
  });

  it("adds a typed scope the issuer does not advertise", () => {
    renderTab();

    openScopes();
    fireEvent.change(screen.getByPlaceholderText("Search options..."), {
      target: { value: "Custom.Read" },
    });
    fireEvent.click(screen.getByRole("option", { name: /Create new option/ }));
    save();

    expect(lastSaved().scope).toEqual(["Custom.Read"]);
  });

  it("seeds saved scopes, including ones the issuer does not advertise", () => {
    renderTab({ client: client(undefined, { scope: ["openid", "extra"] }) });
    save();

    expect(lastSaved().scope).toBeUndefined();
    expect(screen.getByText("extra")).toBeTruthy();
  });

  it("omits an unset scope on an unrelated save", () => {
    renderTab();
    save();

    expect(lastSaved().scope).toBeUndefined();
  });

  it("sends an empty array when saved scopes are cleared", () => {
    renderTab({ client: client(undefined, { scope: ["openid"] }) });
    fireEvent.click(scopesField());
    fireEvent.click(screen.getByRole("option", { name: /openid/ }));
    save();

    expect(lastSaved().scope).toEqual([]);
  });
});

describe("client overview read-only access", () => {
  it("disables every field and hides Save without org:admin", () => {
    auth.isOrgAdmin = false;
    const { container } = renderTab({
      client: client(undefined, { scope: ["openid"], audience: "aud" }),
    });

    expect(screen.queryByRole("button", { name: "Save changes" })).toBeNull();
    const controls = [
      ...container.querySelectorAll("fieldset input, fieldset select"),
    ];
    expect(controls.length).toBeGreaterThan(0);
    for (const control of controls) {
      expect(isDisabled(control)).toBe(true);
    }
    expect(isDisabled(screen.getByRole("combobox", { name: "Scopes" }))).toBe(
      true,
    );
    expect(
      screen
        .getByText("key set")
        .closest("[data-required-scope]")!
        .getAttribute("data-required-scope"),
    ).toBe("org:admin");
    expect(
      screen
        .getByRole("button", { name: "Delete client" })
        .closest("[data-required-scope]")!
        .getAttribute("data-required-scope"),
    ).toBe("org:admin");
  });

  it("hides secret rotation without org:admin", () => {
    auth.isOrgAdmin = false;
    renderTab();

    expect(screen.queryByLabelText("Rotate client secret")).toBeNull();
    expect(screen.queryByText(/encrypted at rest/)).toBeNull();
  });

  it("shows refetched values rather than a stale draft without org:admin", () => {
    auth.isOrgAdmin = false;
    const view = renderTab({
      client: client(undefined, { scope: ["openid"], audience: "old-aud" }),
    });

    view.rerenderWith({
      client: client(AuthMethod.PrivateKeyJwt, {
        scope: ["profile"],
        audience: "new-aud",
        tokenEndpointAuthAudienceFormat: AuthAudienceFormat.TokenEndpoint,
      }),
    });

    expect((screen.getByLabelText("Audience") as HTMLInputElement).value).toBe(
      "new-aud",
    );
    const scopes = scopesField().parentElement!.textContent;
    expect(scopes).toContain("profile");
    expect(scopes).not.toContain("openid");
    expect(
      (
        screen.getByRole("combobox", {
          name: "Authentication method",
        }) as HTMLSelectElement
      ).value,
    ).toBe(AuthMethod.PrivateKeyJwt);
    expect(
      (
        screen.getByRole("combobox", {
          name: "Client assertion audience",
        }) as HTMLSelectElement
      ).value,
    ).toBe(AuthAudienceFormat.TokenEndpoint);
  });

  it("enables fields and Save for org admins", () => {
    renderTab();

    expect(screen.getByRole("button", { name: "Save changes" })).toBeTruthy();
    expect(
      isDisabled(
        screen.getByRole("combobox", { name: "Authentication method" }),
      ),
    ).toBe(false);
  });
});

describe("client overview settings", () => {
  it("shows a CIMD client's generated client ID read-only", () => {
    renderTab({
      client: client(undefined, {
        clientId: "https://app.example.com/cimd/client-1",
        clientIdMetadataUri: "https://app.example.com/cimd/client-1",
      }),
    });

    expect(field("Client ID").textContent).toContain(
      "https://app.example.com/cimd/client-1",
    );
    expect(screen.queryByRole("textbox", { name: "Client ID" })).toBeNull();
  });

  it("omits an unchanged client ID without asking to confirm", () => {
    renderTab();

    expect(
      (screen.getByRole("textbox", { name: "Client ID" }) as HTMLInputElement)
        .value,
    ).toBe("upstream-client");
    save();

    expect(screen.queryByText(/Confirm change/)).toBeNull();
    expect(lastSaved().clientId).toBeUndefined();
  });

  it("confirms before saving a corrected client ID", () => {
    renderTab();

    fireEvent.change(screen.getByRole("textbox", { name: "Client ID" }), {
      target: { value: "  corrected-client  " },
    });
    save();

    expect(mutation.mutate).not.toHaveBeenCalled();
    fireEvent.click(
      screen.getByRole("button", {
        name: "Confirm change to corrected-client",
      }),
    );
    expect(lastSaved().clientId).toBe("corrected-client");
  });

  it("blocks saving an empty client ID", () => {
    renderTab();

    fireEvent.change(screen.getByRole("textbox", { name: "Client ID" }), {
      target: { value: "  " },
    });

    expect(
      (
        screen.getByRole("button", {
          name: "Save changes",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
  });

  it("renames from the header, trimmed, on its own request", async () => {
    mutation.mutateAsync.mockResolvedValue({});
    renderTab();

    fireEvent.click(screen.getByTitle("Rename client"));
    const input = screen.getByLabelText("Name");
    expect((input as HTMLInputElement).value).toBe("");
    fireEvent.change(input, { target: { value: "  Production login  " } });
    fireEvent.keyDown(input, { key: "Enter" });

    await vi.waitFor(() =>
      expect(mutation.mutateAsync).toHaveBeenLastCalledWith({
        request: {
          updateRemoteSessionClientForm: {
            id: "client-1",
            displayName: "Production login",
          },
        },
      }),
    );
    save();
    expect(lastSaved().displayName).toBeUndefined();
  });

  it("clears a name with an empty string", async () => {
    mutation.mutateAsync.mockResolvedValue({});
    renderTab({ client: client(undefined, { displayName: "Old name" }) });

    expect(screen.getByText("Old name")).toBeTruthy();
    fireEvent.click(screen.getByTitle("Rename client"));
    const input = screen.getByLabelText("Name");
    fireEvent.change(input, { target: { value: "" } });
    fireEvent.keyDown(input, { key: "Enter" });

    await vi.waitFor(() =>
      expect(
        mutation.mutateAsync.mock.lastCall![0].request
          .updateRemoteSessionClientForm.displayName,
      ).toBe(""),
    );
  });

  it("saves a trimmed audience", () => {
    renderTab();

    fireEvent.change(screen.getByLabelText("Audience"), {
      target: { value: "  api://example  " },
    });
    save();

    expect(lastSaved().audience).toBe("api://example");
  });

  it("clears an emptied audience and shows it empty after saving", async () => {
    renderTab({ client: client(undefined, { audience: "old-aud" }) });

    fireEvent.change(screen.getByLabelText("Audience"), {
      target: { value: "  " },
    });
    save();

    expect(lastSaved().audience).toBe("");

    expect((screen.getByLabelText("Audience") as HTMLInputElement).value).toBe(
      "  ",
    );

    await act(async () => {
      await mutation.onSuccess?.({
        clientId: "upstream-client",
        audience: "",
      });
    });
    expect((screen.getByLabelText("Audience") as HTMLInputElement).value).toBe(
      "",
    );
  });

  it("omits an unset audience on an unrelated save", () => {
    renderTab();
    save();

    expect(lastSaved().audience).toBeUndefined();
  });

  it("hides secret rotation when private_key_jwt is selected", () => {
    renderTab({ client: client(AuthMethod.PrivateKeyJwt) });

    expect(screen.queryByText("Rotate client secret")).toBeNull();
    expect(
      screen.getByText(/existing client secret is retained but not used/),
    ).toBeTruthy();
  });

  it("sends a new client secret", () => {
    renderTab();

    fireEvent.change(screen.getByLabelText("Rotate client secret"), {
      target: { value: "new-secret" },
    });
    save();

    expect(lastSaved().clientSecret).toBe("new-secret");
  });

  it("clears and omits an unsaved secret after switching to private_key_jwt", () => {
    renderTab();

    fireEvent.change(screen.getByLabelText("Rotate client secret"), {
      target: { value: "staged-secret" },
    });
    fireEvent.change(
      screen.getByRole("combobox", { name: "Authentication method" }),
      { target: { value: AuthMethod.PrivateKeyJwt } },
    );

    expect(screen.queryByText("Rotate client secret")).toBeNull();
    save();
    expect(lastSaved()).toEqual(
      expect.objectContaining({
        id: "client-1",
        tokenEndpointAuthMethod: AuthMethod.PrivateKeyJwt,
      }),
    );
    expect(lastSaved()).not.toHaveProperty("clientSecret");
    expect(lastSaved()).not.toHaveProperty("tokenEndpointAuthAudienceFormat");

    fireEvent.change(
      screen.getByRole("combobox", { name: "Authentication method" }),
      { target: { value: AuthMethod.ClientSecretBasic } },
    );
    expect(
      (screen.getByLabelText("Rotate client secret") as HTMLInputElement).value,
    ).toBe("");
  });

  it("hides private_key_jwt when no signing key set is attached", () => {
    renderTab({ client: client(undefined, { jsonWebKeySetId: undefined }) });

    expect(
      screen.queryByRole("option", { name: AuthMethod.PrivateKeyJwt }),
    ).toBeNull();
  });

  it("discards an unsaved private_key_jwt selection when the key set is detached", () => {
    const view = renderTab();
    fireEvent.change(
      screen.getByRole("combobox", { name: "Authentication method" }),
      { target: { value: AuthMethod.PrivateKeyJwt } },
    );

    view.rerenderWith({
      client: client(undefined, { jsonWebKeySetId: undefined }),
    });

    expect(
      (
        screen.getByRole("combobox", {
          name: "Authentication method",
        }) as HTMLSelectElement
      ).value,
    ).toBe(AuthMethod.ClientSecretBasic);
  });

  it("preserves an unset assertion audience on an unrelated save", () => {
    renderTab();
    save();

    expect(lastSaved().tokenEndpointAuthAudienceFormat).toBeUndefined();
  });

  it("saves an explicitly selected token endpoint audience", () => {
    renderTab({ client: client(AuthMethod.PrivateKeyJwt) });

    fireEvent.change(
      screen.getByRole("combobox", { name: "Client assertion audience" }),
      { target: { value: AuthAudienceFormat.TokenEndpoint } },
    );
    save();

    expect(lastSaved().tokenEndpointAuthAudienceFormat).toBe(
      AuthAudienceFormat.TokenEndpoint,
    );
  });

  it("hides the legacy callback switch from everyone but platform admins", () => {
    renderTab();

    expect(screen.queryByRole("switch")).toBeNull();
  });

  it("sends the legacy callback flag only when a platform admin changes it", () => {
    auth.isPlatformAdmin = true;
    renderTab({ client: client(undefined, { legacyCallbackUrl: true }) });

    const toggle = screen.getByRole("switch");
    expect(toggle.getAttribute("aria-checked")).toBe("true");

    save();
    expect(lastSaved().legacyCallbackUrl).toBeUndefined();

    fireEvent.click(toggle);
    save();
    expect(lastSaved().legacyCallbackUrl).toBe(false);
  });
});

describe("client overview connection limits", () => {
  it("offers connection limits for a client people connect through", () => {
    renderTab();

    expect(screen.getByRole("button", { name: "Advanced" })).toBeTruthy();
  });

  it("leaves connection limits out for a service account", () => {
    renderTab({ client: client(undefined, { credentialOwner: "self" }) });

    expect(screen.queryByRole("button", { name: "Advanced" })).toBeNull();
    expect(screen.queryByText("Connection limits")).toBeNull();
  });
});

describe("client overview registration and danger zone", () => {
  it("offers rotation when the issuer publishes a registration endpoint", () => {
    renderTab();

    fireEvent.click(screen.getByRole("button", { name: "Rotate client" }));
    expect(screen.getByText("rotate dialog")).toBeTruthy();
  });

  it("offers no rotation without a registration endpoint", () => {
    renderTab({ issuer: issuer({ registrationEndpoint: undefined }) });

    expect(screen.queryByRole("button", { name: "Rotate client" })).toBeNull();
    expect(screen.getByText(/publishes no registration endpoint/)).toBeTruthy();
  });

  it("opens the delete dialog", () => {
    renderTab();

    fireEvent.click(screen.getByRole("button", { name: "Delete client" }));
    expect(screen.getByText("delete dialog")).toBeTruthy();
  });
});
