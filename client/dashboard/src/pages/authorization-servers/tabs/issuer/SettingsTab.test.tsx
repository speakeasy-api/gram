import type { RemoteSessionIssuer } from "@gram/client/models/components/remotesessionissuer.js";
import {
  act,
  cleanup,
  fireEvent,
  render as renderView,
  screen,
} from "@testing-library/react";
import type { ReactElement, ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { SettingsTab } from "./SettingsTab";

const mutation = vi.hoisted(() => ({
  mutate: vi.fn(),
  refresh: vi.fn(),
  onSuccess: undefined as (() => Promise<void>) | undefined,
}));

vi.mock("@/components/asset-image-upload-field", () => ({
  AssetImageUploadField: () => null,
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({}),
  useIsPlatformAdmin: () => false,
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasAnyScope: () => true }),
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock("@gram/client/react-query/organizationRemoteSessionIssuer.js", () => ({
  invalidateAllOrganizationRemoteSessionIssuer: vi.fn(),
}));
vi.mock("@gram/client/react-query/organizationRemoteSessionIssuers.js", () => ({
  invalidateAllOrganizationRemoteSessionIssuers: vi.fn(),
}));
vi.mock(
  "@gram/client/react-query/refreshOrganizationRemoteSessionIssuerMetadata.js",
  () => ({
    useRefreshOrganizationRemoteSessionIssuerMetadataMutation: () => ({
      mutate: mutation.refresh,
      isPending: false,
    }),
  }),
);
vi.mock(
  "@gram/client/react-query/updateOrganizationRemoteSessionIssuer.js",
  () => ({
    useUpdateOrganizationRemoteSessionIssuerMutation: (options: {
      onSuccess: () => Promise<void>;
    }) => {
      mutation.onSuccess = options.onSuccess;
      return { mutate: mutation.mutate, isPending: false, error: null };
    },
  }),
);
vi.mock("@/lib/authorization-servers", () => ({
  ScopeMultiSelect: ({
    options,
    onValueChange,
  }: {
    options: string[];
    onValueChange: (value: string[]) => void;
  }) =>
    options.map((scope) => (
      <button key={scope} onClick={() => onValueChange([scope])}>
        Pick {scope}
      </button>
    )),
}));
vi.mock("../../ExistingIssuerLink", () => ({ ExistingIssuerLink: () => null }));
vi.mock("../../AuthorizationServers", () => ({
  DeleteIssuerDialog: () => null,
}));
vi.mock("./IssuerTunnelSelector", () => ({ IssuerTunnelSelector: () => null }));
vi.mock(
  "../../../mcp/x/tabs/settings/sections/authentication/IssuerFormFields",
  () => ({
    EndpointsFields: () => null,
    IssuerUrlField: () => null,
  }),
);
vi.mock(
  "../../../mcp/x/tabs/settings/sections/authentication/IssuerDuplicateWarning",
  () => ({ IssuerDuplicateWarning: () => null }),
);
vi.mock(
  "../../../mcp/x/tabs/settings/sections/authentication/useIssuerDuplicatePreflight",
  () => ({ useIssuerDuplicatePreflight: () => ({ matches: [] }) }),
);
vi.mock(
  "../../../mcp/x/tabs/settings/sections/authentication/useIssuerDiscovery",
  () => ({
    useIssuerDiscovery: () => ({
      issuerUrl: "https://idp.example.com",
      setIssuerUrl: vi.fn(),
      authorizationEndpoint: "https://idp.example.com/authorize",
      setAuthorizationEndpoint: vi.fn(),
      tokenEndpoint: "https://idp.example.com/token",
      setTokenEndpoint: vi.fn(),
      registrationEndpoint: "",
      setRegistrationEndpoint: vi.fn(),
      jwksUri: "",
      setJwksUri: vi.fn(),
      discoveredSnapshot: null,
      discoverProblem: null,
      clearDiscoverError: vi.fn(),
      runDiscover: vi.fn(),
      resetEndpointState: vi.fn(),
      endpointsDiscovered: false,
    }),
    useAutomaticIssuerDiscovery: () => ({
      checking: false,
      fromMetadata: true,
      problem: null,
      retry: undefined,
    }),
  }),
);

const render = (ui: ReactElement) => renderView(ui, { wrapper: MemoryRouter });

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

function issuer(omitScopeFallback?: boolean): RemoteSessionIssuer {
  return {
    id: "issuer-1",
    slug: "example-idp",
    issuer: "https://idp.example.com",
    // The mocked discovery hook always returns these endpoints.
    authorizationEndpoint: "https://idp.example.com/authorize",
    tokenEndpoint: "https://idp.example.com/token",
    scopesSupported: ["openid"],
    omitScopeFallback,
  } as RemoteSessionIssuer;
}

const saved = { ...issuer(), staticHeaderNames: ["X-Access", "X-Tenant"] };

function savedForm(): Record<string, unknown> {
  const [call] = mutation.mutate.mock.calls;
  return call![0].request.updateIssuerRequestBody;
}

describe("saving one section", () => {
  const button = (name: string) => screen.getByRole("button", { name });

  it("sends only that section and leaves other edits unsaved", () => {
    render(<SettingsTab issuer={issuer()} />);
    fireEvent.change(screen.getByLabelText("Display name"), {
      target: { value: "Example" },
    });
    fireEvent.change(screen.getByLabelText("Client setup documentation URL"), {
      target: { value: "https://docs.example.com" },
    });
    fireEvent.click(button("Save client setup"));
    expect(savedForm()).toEqual({
      id: "issuer-1",
      clientSetupDocumentationUrl: "https://docs.example.com",
    });
    expect(screen.getByLabelText("Display name")).toHaveProperty(
      "value",
      "Example",
    );
  });

  it("enables only the edited section", () => {
    render(<SettingsTab issuer={saved} />);
    fireEvent.change(screen.getByLabelText("Slug"), {
      target: { value: "renamed" },
    });
    expect(button("Save Authorization Server")).toHaveProperty(
      "disabled",
      false,
    );
    for (const name of [
      "Save issuer configuration",
      "Save scopes",
      "Save client setup",
    ]) {
      expect(button(name)).toHaveProperty("disabled", true);
    }
  });

  it("counts the headers beside Advanced, and shows nothing without any", () => {
    const { rerender } = render(<SettingsTab issuer={saved} />);
    expect(screen.getByText("2 Headers")).toBeTruthy();
    rerender(<SettingsTab issuer={{ ...saved, staticHeaderNames: ["X-A"] }} />);
    expect(screen.getByText("1 Header")).toBeTruthy();
    rerender(<SettingsTab issuer={{ ...saved, staticHeaderNames: [] }} />);
    expect(screen.queryByText(/\d Headers?$/)).toBeNull();
  });

  it("re-reads the metadata after saving the connection, and only then", async () => {
    render(<SettingsTab issuer={saved} />);
    fireEvent.change(screen.getByLabelText("Slug"), {
      target: { value: "renamed" },
    });
    fireEvent.click(button("Save Authorization Server"));
    await act(async () => mutation.onSuccess?.());
    expect(mutation.refresh).not.toHaveBeenCalled();

    fireEvent.click(button("Advanced"));
    fireEvent.change(screen.getByLabelText("Value for X-Access"), {
      target: { value: "next" },
    });
    fireEvent.click(button("Save issuer configuration"));
    await act(async () => mutation.onSuccess?.());
    expect(mutation.refresh).toHaveBeenCalledWith({
      request: { riskIDRequestBody: { id: "issuer-1" } },
    });
  });
});

describe("issuer settings scope section", () => {
  const pickScope = (scope: string) =>
    fireEvent.click(screen.getByRole("button", { name: `Pick ${scope}` }));
  const toggle = () =>
    screen.getByRole("switch", {
      name: "Request default scopes when the MCP server advertises none",
    });
  const save = () =>
    fireEvent.click(screen.getByRole("button", { name: "Save scopes" }));

  it("seeds the omit-scope-fallback switch from the saved issuer", () => {
    render(<SettingsTab issuer={issuer(true)} />);

    expect(toggle().getAttribute("aria-checked")).toBe("true");
  });

  // Saving the override must not write false over a NULL the issuer never set.
  it("leaves the switch out of the form when it was not touched", () => {
    render(<SettingsTab issuer={issuer()} />);

    pickScope("openid");
    save();

    expect(savedForm()).toEqual({ id: "issuer-1", scopeOverride: ["openid"] });
  });

  it("has nothing to save when the switch is back at its saved value", () => {
    render(<SettingsTab issuer={issuer()} />);

    fireEvent.click(toggle());
    fireEvent.click(toggle());
    save();

    expect(mutation.mutate).not.toHaveBeenCalled();
  });

  it("saves the switch on after it is toggled", () => {
    render(<SettingsTab issuer={issuer(false)} />);

    fireEvent.click(toggle());
    save();

    expect(savedForm()).toMatchObject({ omitScopeFallback: true });
  });

  it("saves false when the switch is turned off from on", () => {
    render(<SettingsTab issuer={issuer(true)} />);

    fireEvent.click(toggle());
    expect(toggle().getAttribute("aria-checked")).toBe("false");
    save();

    expect(savedForm()).toMatchObject({ omitScopeFallback: false });
  });
});

describe("issuer static headers", () => {
  const click = (name: string) =>
    fireEvent.click(screen.getByRole("button", { name }));
  const type = (label: string, value: string) =>
    fireEvent.change(screen.getByLabelText(label), { target: { value } });
  const advanced = () => screen.getByRole("button", { name: "Advanced" });

  it("starts folded under Advanced", () => {
    render(<SettingsTab issuer={issuer()} />);
    expect(advanced().getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("Static headers")).toBeNull();
    fireEvent.click(advanced());
    expect(screen.getByText("No static headers.")).toBeTruthy();
  });

  it("starts folded with saved headers and stays open over unsaved edits", () => {
    render(<SettingsTab issuer={saved} />);
    expect(advanced().getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(advanced());
    expect(advanced()).toHaveProperty("disabled", false);
    type("Value for X-Access", "next");
    expect(advanced()).toHaveProperty("disabled", true);
  });

  it("never shows a saved value", () => {
    render(<SettingsTab issuer={saved} />);
    fireEvent.click(advanced());
    const value = screen.getByLabelText("Value for X-Access");
    expect(value).toHaveProperty("value", "");
    expect(value.getAttribute("type")).toBe("password");
  });

  it("replaces one value and keeps the others", () => {
    render(<SettingsTab issuer={saved} />);
    fireEvent.click(advanced());
    type("Value for X-Access", "next");
    click("Save issuer configuration");
    expect(savedForm().staticHeaders).toEqual({
      "X-Access": "next",
      "X-Tenant": "",
    });
  });

  it("has nothing to save when an edit is typed and cleared again", () => {
    render(<SettingsTab issuer={saved} />);
    fireEvent.click(advanced());
    type("Value for X-Access", "next");
    type("Value for X-Access", "");
    click("Save issuer configuration");
    expect(mutation.mutate).not.toHaveBeenCalled();
  });

  it("needs a value for a renamed header", () => {
    render(<SettingsTab issuer={{ ...saved, staticHeaderNames: ["X-Old"] }} />);
    fireEvent.click(advanced());
    type("Header name", "X-Workspace.Id");
    expect(
      screen.getByText("Enter a value for “X-Workspace.Id”."),
    ).toBeTruthy();
    click("Save issuer configuration");
    expect(mutation.mutate).not.toHaveBeenCalled();
    type("Value for X-Workspace.Id", "workspace");
    click("Save issuer configuration");
    expect(savedForm().staticHeaders).toEqual({
      "X-Workspace.Id": "workspace",
    });
  });

  it("rejects duplicate and reserved names before saving", () => {
    render(
      <SettingsTab issuer={{ ...saved, staticHeaderNames: ["X-Access"] }} />,
    );
    fireEvent.click(advanced());
    click("Add header");
    const name = screen.getAllByLabelText("Header name")[1]!;
    fireEvent.change(name, { target: { value: "x-access" } });
    expect(screen.getByText(/is listed twice/)).toBeTruthy();
    fireEvent.change(name, { target: { value: "Authorization" } });
    expect(screen.getByText(/“Authorization” can't be used/)).toBeTruthy();
    click("Save issuer configuration");
    expect(mutation.mutate).not.toHaveBeenCalled();
  });

  it("accepts a gateway's own header name but not a malformed one", () => {
    render(<SettingsTab issuer={issuer()} />);
    fireEvent.click(advanced());
    click("Add header");
    type("Header name", "Api_Key");
    expect(screen.getByText(/“Api_Key” can't be a header name/)).toBeTruthy();
    type("Header name", "Ocp-Apim-Subscription-Key");
    type("Value for Ocp-Apim-Subscription-Key", "key");
    click("Save issuer configuration");
    expect(savedForm().staticHeaders).toEqual({
      "Ocp-Apim-Subscription-Key": "key",
    });
  });

  it("can undo removing headers and explicitly remove all of them", () => {
    render(<SettingsTab issuer={saved} />);
    fireEvent.click(advanced());
    click("Remove X-Access");
    click("Undo header changes");
    expect(screen.getByLabelText("Value for X-Access")).toBeTruthy();
    click("Remove X-Access");
    click("Remove X-Tenant");
    click("Save issuer configuration");
    expect(savedForm().staticHeaders).toEqual({});
  });
});
