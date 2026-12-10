import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { UserIdentitySessionControls } from "./UserIdentitySessionControls";

const testState = vi.hoisted(() => ({
  hasScope: true,
  mutate: vi.fn(),
  updatePending: false,
  updateError: null as Error | null,
  presets: [] as {
    clientIdMetadataUri: string;
    displayName: string;
    enabled: boolean;
    isPattern: boolean;
    vendorKey: string;
  }[],
  presetsLoading: false,
  presetsError: false,
}));

// Mirrors the real RequireScope contract: it disables (rather than hides)
// component-level children and supports the render-function form.
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
  }: {
    children: ReactNode | ((props: { disabled: boolean }) => ReactNode);
  }) => (
    <>
      {typeof children === "function"
        ? children({ disabled: !testState.hasScope })
        : children}
    </>
  ),
}));

vi.mock("@gram/client/react-query/cimdClientPresets.js", () => ({
  useCimdClientPresets: () => ({
    data: { items: testState.presets },
    isLoading: testState.presetsLoading,
    isError: testState.presetsError,
  }),
}));

vi.mock("@gram/client/react-query/updateUserSessionIssuer.js", () => ({
  useUpdateUserSessionIssuerMutation: () => ({
    mutate: testState.mutate,
    isPending: testState.updatePending,
    isError: testState.updateError !== null,
    error: testState.updateError,
  }),
}));

vi.mock("@gram/client/react-query/userSessionIssuer.js", () => ({
  invalidateAllUserSessionIssuer: vi.fn(),
}));

vi.mock("@gram/client/react-query/userSessionIssuers.js", () => ({
  invalidateAllUserSessionIssuers: vi.fn(),
}));

// The allowlist editor has its own queries; this suite covers the mode choice.
vi.mock("./CimdCustomClientsField", () => ({
  CimdCustomClientsField: () => null,
}));

vi.mock("@/components/sessions/useCanManageIssuerClients", () => ({
  useIssuerClientManagement: () => ({ canManage: true, resolved: true }),
}));
vi.mock("@/components/sessions/RegisterClientAction", () => ({
  RegisterClientAction: () => (
    <button type="button">Register OAuth client</button>
  ),
}));

vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));

const toastMock = vi.hoisted(() => ({
  error: vi.fn(),
  success: vi.fn(),
  warning: vi.fn(),
}));

vi.mock("sonner", () => ({ toast: toastMock }));

function issuer(
  mode: UserSessionIssuer["clientIdMetadataAdmissionMode"],
  selfRegistration: UserSessionIssuer["dynamicClientRegistrationAdmissionMode"] = "enabled",
): UserSessionIssuer {
  return {
    allowedRedirectHosts: [],
    authnChallengeMode: "chain",
    authorizationServerMode: "endpoint",
    clientIdMetadataAdmissionMode: mode,
    dynamicClientRegistrationAdmissionMode: selfRegistration,
    createdAt: new Date(0),
    id: "issuer-1",
    organizationId: "org-1",
    projectId: "project-1",
    sessionDurationHours: 24,
    useAuthenticationHost: false,
    issuerUrlPinned: false,
    slug: "issuer",
    updatedAt: new Date(0),
  };
}

beforeEach(() => {
  testState.hasScope = true;
  testState.updatePending = false;
  testState.updateError = null;
  testState.presetsLoading = false;
  testState.presetsError = false;
  testState.presets = [
    {
      clientIdMetadataUri: "https://claude.ai/oauth/mcp-oauth-client-metadata",
      displayName: "Anthropic (Claude)",
      enabled: true,
      isPattern: false,
      vendorKey: "anthropic",
    },
    {
      clientIdMetadataUri: "https://retired.example.com/client.json",
      displayName: "Retired Vendor",
      enabled: false,
      isPattern: false,
      vendorKey: "retired",
    },
  ];
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe("UserIdentitySessionControls self-registration", () => {
  function selfRegistration(name: "On" | "Off"): HTMLElement {
    return within(
      screen.getByRole("radiogroup", { name: "Self-registration" }),
    ).getByRole("radio", { name });
  }

  it("shows the saved mode and saves a change with the panel's Save", () => {
    render(<UserIdentitySessionControls userSessionIssuer={issuer("open")} />);

    expect(selfRegistration("On").getAttribute("aria-checked")).toBe("true");
    fireEvent.click(selfRegistration("Off"));
    fireEvent.click(screen.getByRole("button", { name: /Sav(e|ing)/ }));

    expect(testState.mutate).toHaveBeenCalledWith({
      request: {
        updateUserSessionIssuerForm: {
          id: "issuer-1",
          dynamicClientRegistrationAdmissionMode: "disabled",
        },
      },
    });
  });

  it("has no session length field; a save never carries it", () => {
    render(<UserIdentitySessionControls userSessionIssuer={issuer("open")} />);

    expect(screen.queryByLabelText("Session length")).toBeNull();
    expect(
      screen.queryByText("Only org admins can change session length."),
    ).toBeNull();

    fireEvent.click(selfRegistration("Off"));
    fireEvent.click(screen.getByRole("button", { name: /Sav(e|ing)/ }));

    expect(testState.mutate).toHaveBeenCalledWith({
      request: {
        updateUserSessionIssuerForm: {
          id: "issuer-1",
          dynamicClientRegistrationAdmissionMode: "disabled",
        },
      },
    });
  });

  it("sends client access and self-registration together from one Save", () => {
    render(<UserIdentitySessionControls userSessionIssuer={issuer("open")} />);

    fireEvent.click(
      within(
        screen.getByRole("radiogroup", { name: "Client access" }),
      ).getByRole("radio", { name: "Verified clients" }),
    );
    fireEvent.click(selfRegistration("Off"));
    fireEvent.click(screen.getByRole("button", { name: /Sav(e|ing)/ }));

    expect(testState.mutate).toHaveBeenCalledTimes(1);
    expect(testState.mutate).toHaveBeenCalledWith({
      request: {
        updateUserSessionIssuerForm: {
          id: "issuer-1",
          clientIdMetadataAdmissionMode: "presets",
          dynamicClientRegistrationAdmissionMode: "disabled",
        },
      },
    });
  });

  it("warns before saving when the selection would lock out new clients", () => {
    render(
      <UserIdentitySessionControls userSessionIssuer={issuer("disabled")} />,
    );
    expect(screen.queryByText(/can't connect by themselves/)).toBeNull();

    fireEvent.click(selfRegistration("Off"));

    expect(screen.getByText(/can't connect by themselves/)).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Register OAuth client" }),
    ).toBeTruthy();
  });

  it("warns on a saved lockout and clears once client documents are allowed", () => {
    render(
      <UserIdentitySessionControls
        userSessionIssuer={issuer("disabled", "disabled")}
      />,
    );
    expect(screen.getByText(/can't connect by themselves/)).toBeTruthy();

    fireEvent.click(
      within(
        screen.getByRole("radiogroup", { name: "Client access" }),
      ).getByRole("radio", { name: "Any client" }),
    );

    expect(screen.queryByText(/can't connect by themselves/)).toBeNull();
  });
});

describe("UserIdentitySessionControls while another MCP sign-in is picked", () => {
  function selfRegistration(name: "On" | "Off"): HTMLElement {
    return within(
      screen.getByRole("radiogroup", { name: "Self-registration" }),
    ).getByRole("radio", { name });
  }
  const save = () => screen.getByRole("button", { name: /Sav(e|ing)/ });

  it("locks, keeps the saved MCP sign-in's unsaved edits, and gives them back when it is picked again", () => {
    const saved = issuer("open");
    const { rerender } = render(
      <UserIdentitySessionControls userSessionIssuer={saved} />,
    );
    fireEvent.click(selfRegistration("Off"));
    expect(save()).toHaveProperty("disabled", false);

    rerender(
      <UserIdentitySessionControls
        userSessionIssuer={saved}
        signInChangePending
      />,
    );
    expect(selfRegistration("Off")).toHaveProperty("disabled", true);
    expect(save()).toHaveProperty("disabled", true);
    fireEvent.click(save());
    expect(testState.mutate).not.toHaveBeenCalled();

    rerender(<UserIdentitySessionControls userSessionIssuer={saved} />);
    expect(selfRegistration("Off").getAttribute("aria-checked")).toBe("true");
    fireEvent.click(save());
    expect(testState.mutate).toHaveBeenCalledWith({
      request: {
        updateUserSessionIssuerForm: {
          id: "issuer-1",
          dynamicClientRegistrationAdmissionMode: "disabled",
        },
      },
    });
  });

  it("drops the edits once the saved MCP sign-in changes", () => {
    const { rerender } = render(
      <UserIdentitySessionControls userSessionIssuer={issuer("open")} />,
    );
    fireEvent.click(selfRegistration("Off"));
    rerender(
      <UserIdentitySessionControls
        userSessionIssuer={{ ...issuer("open"), id: "issuer-2" }}
      />,
    );
    expect(selfRegistration("On").getAttribute("aria-checked")).toBe("true");
    expect(save()).toHaveProperty("disabled", true);
  });

  it.each([
    [
      "a project's MCP sign-in, after a failed save",
      "project-1",
      new Error("Save failed"),
      "These settings belong to issuer, the saved MCP sign-in. Save the new MCP sign-in, or pick issuer again, to change them.",
    ],
    [
      "an organization's MCP sign-in",
      "",
      null,
      "These settings belong to issuer, the saved MCP sign-in, and are managed in your organization's settings.",
    ],
  ])(
    "names the saved MCP sign-in and how to change it for %s",
    (_name, projectId, error, notice) => {
      testState.updateError = error;
      render(
        <UserIdentitySessionControls
          userSessionIssuer={{ ...issuer("open"), projectId }}
          signInChangePending
        />,
      );
      expect(screen.getByText(notice)).toBeDefined();
      if (error)
        expect(screen.getByRole("alert").textContent).toBe("Save failed");
    },
  );
});
