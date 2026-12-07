import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import CliCallback from "./CliCallback";

const mocks = vi.hoisted(() => ({
  createKey: vi.fn(),
  authorizeCode: vi.fn(),
  switchScopes: vi.fn(),
  refetch: vi.fn(),
  locationSetter: vi.fn(),
  locationReplace: vi.fn(),
  useSessionData: vi.fn(),
}));

vi.mock("@/contexts/Auth", () => ({ useSessionData: mocks.useSessionData }));
vi.mock("@gram/client/react-query/createAPIKey", () => ({
  useCreateAPIKeyMutation: () => ({ mutateAsync: mocks.createKey }),
}));
vi.mock("@gram/client/react-query/cliAuthAuthorize", () => ({
  useCliAuthAuthorizeMutation: () => ({ mutateAsync: mocks.authorizeCode }),
}));
vi.mock("@gram/client/react-query/switchScopes", () => ({
  useSwitchScopesMutation: () => ({ mutateAsync: mocks.switchScopes }),
}));

const validChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM";
const validCallback = "http://127.0.0.1:5555/callback?state=cli-state-token";

const orgA = {
  id: "<ORG_A>",
  name: "Alpha Workspace",
  slug: "alpha",
  projects: [{ id: "proj-a", name: "Alpha Project", slug: "alpha-project" }],
};

const orgB = {
  id: "<ORG_B>",
  name: "Beta Workspace",
  slug: "beta",
  projects: [{ id: "proj-b", name: "Beta Project", slug: "beta-project" }],
};

/** Signs in a member of Alpha Workspace and Beta Workspace. */
function mockMemberSession(activeOrganizationId: string) {
  const organization = activeOrganizationId === orgB.id ? orgB : orgA;
  mocks.useSessionData.mockReturnValue({
    status: "success",
    session: {
      session: "<SESSION>",
      activeOrganizationId,
      organizations: [orgA, orgB],
      organization,
      user: { email: "dev@example.com" },
      refetch: mocks.refetch,
    },
  });
}

let originalLocation: Location | undefined;
let originalTopDescriptor: PropertyDescriptor | undefined;

beforeEach(() => {
  localStorage.clear();
  mocks.locationSetter.mockReset();
  mocks.locationReplace.mockReset();
  mocks.createKey.mockReset().mockResolvedValue({ key: "test-key" });
  mocks.authorizeCode.mockReset().mockResolvedValue({
    code: "one-time-code",
    expiresIn: 300,
    redirectUrl:
      "http://127.0.0.1:5555/callback?code=one-time-code&state=cli-state-token",
  });
  mocks.switchScopes.mockReset().mockResolvedValue(undefined);
  mocks.refetch.mockReset().mockResolvedValue({
    session: "<SESSION>",
    activeOrganizationId: orgB.id,
    organization: orgB,
  });

  originalLocation = window.location;
  // @ts-expect-error test-only location replacement for redirect assertion
  delete window.location;
  Object.defineProperty(window, "location", {
    configurable: true,
    value: {
      get href() {
        return "https://app.example/?from_cli=true&cli_callback_url=http%3A%2F%2F127.0.0.1%3A5555%2Fcallback";
      },
      set href(value: string) {
        mocks.locationSetter(value);
      },
      replace: mocks.locationReplace,
    },
  });

  originalTopDescriptor = Object.getOwnPropertyDescriptor(window, "top");
});

afterEach(() => {
  cleanup();
  if (originalLocation) {
    Object.defineProperty(window, "location", {
      configurable: true,
      value: originalLocation,
    });
  }
  if (originalTopDescriptor) {
    Object.defineProperty(window, "top", originalTopDescriptor);
  }
  vi.clearAllMocks();
});

describe("CliCallback", () => {
  it("sends an unauthenticated session to login with the callback destination", async () => {
    mocks.useSessionData.mockReturnValue({
      status: "success",
      session: null,
    });

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    await waitFor(() => {
      expect(mocks.locationSetter).toHaveBeenCalledWith(
        "/login?redirect=https%3A%2F%2Fapp.example%2F%3Ffrom_cli%3Dtrue%26cli_callback_url%3Dhttp%253A%252F%252F127.0.0.1%253A5555%252Fcallback",
      );
    });
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
  });

  it("sends an authenticated zero-org session to sign-up with the callback destination", async () => {
    mocks.useSessionData.mockReturnValue({
      status: "success",
      session: {
        session: "<SESSION>",
        activeOrganizationId: "",
        organizations: [],
        organization: { id: "", name: "", slug: "", projects: [] },
        user: { email: "dev@example.com" },
        refetch: mocks.refetch,
      },
    });

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    await waitFor(() => {
      expect(mocks.locationSetter).toHaveBeenCalledWith(
        "/sign-up?redirect=https%3A%2F%2Fapp.example%2F%3Ffrom_cli%3Dtrue%26cli_callback_url%3Dhttp%253A%252F%252F127.0.0.1%253A5555%252Fcallback",
      );
    });

    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
  });

  it("waits for explicit confirmation before authorizing a CLI producer code", async () => {
    mockMemberSession(orgA.id);

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        projectSlug="unknown-query-project"
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    expect(
      await screen.findByRole("button", { name: "Approve sign-in" }),
    ).toBeTruthy();
    expect(screen.getByText("Alpha Workspace")).toBeTruthy();
    expect(screen.getByText("Organization-wide CLI access")).toBeTruthy();
    expect(screen.getByText("Alpha Project")).toBeTruthy();
    expect(screen.getByText("127.0.0.1:5555")).toBeTruthy();
    expect(screen.getByText("dev@example.com")).toBeTruthy();
    // Query-supplied project text that does not match a server project is not shown.
    expect(screen.queryByText("unknown-query-project")).toBeNull();
    expect(screen.queryByText("cli-state-token")).toBeNull();

    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
    expect(mocks.locationReplace).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Approve sign-in" }));

    await waitFor(() => {
      expect(mocks.locationReplace).toHaveBeenCalledTimes(1);
    });

    expect(mocks.authorizeCode).toHaveBeenCalledWith({
      request: {
        gramSession: "<SESSION>",
        authorizeRequestBody: {
          codeChallenge: validChallenge,
          codeChallengeMethod: "S256",
          callbackUrl: validCallback,
          organizationId: orgA.id,
          keyScope: "producer",
          projectSlug: "alpha-project",
        },
      },
    });
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();

    const target = new URL(mocks.locationReplace.mock.calls[0]![0] as string);
    expect(target.origin).toBe("http://127.0.0.1:5555");
    expect(target.searchParams.get("state")).toBe("cli-state-token");
    expect(target.searchParams.get("code")).toBe("one-time-code");
    expect(target.searchParams.get("api_key")).toBeNull();
  });

  it("leaves a device-agent PKCE code at the server's default key scope after confirmation", async () => {
    mockMemberSession(orgA.id);

    render(
      <CliCallback
        localCallbackUrl="http://127.0.0.1:5555/callback"
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
      />,
    );

    expect(
      await screen.findByRole("button", { name: "Approve sign-in" }),
    ).toBeTruthy();
    expect(screen.getByText("Per-user device access")).toBeTruthy();
    expect(screen.getByText("Project")).toBeTruthy();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Approve sign-in" }));

    await waitFor(() => {
      expect(mocks.authorizeCode).toHaveBeenCalledTimes(1);
    });
    expect(
      mocks.authorizeCode.mock.calls[0]![0].request.authorizeRequestBody
        .keyScope,
    ).toBeUndefined();
    expect(mocks.createKey).not.toHaveBeenCalled();
  });

  it("requires confirmation before switching organizations and authorizing", async () => {
    mockMemberSession(orgA.id);

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        organizationId={orgB.id}
        projectSlug="beta-project"
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    expect(
      await screen.findByRole("button", { name: "Approve sign-in" }),
    ).toBeTruthy();
    expect(screen.getByText("Beta Workspace")).toBeTruthy();
    expect(
      screen.getByText(
        /Approving switches your active organization from Alpha Workspace to Beta Workspace/,
      ),
    ).toBeTruthy();
    expect(screen.getByText("Beta Project")).toBeTruthy();

    expect(mocks.switchScopes).not.toHaveBeenCalled();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Approve sign-in" }));

    await waitFor(() => {
      expect(mocks.locationReplace).toHaveBeenCalledTimes(1);
    });

    expect(mocks.switchScopes).toHaveBeenCalledTimes(1);
    expect(mocks.switchScopes).toHaveBeenCalledWith({
      request: { organizationId: orgB.id, gramSession: "<SESSION>" },
    });
    expect(mocks.authorizeCode).toHaveBeenCalledWith({
      request: {
        gramSession: "<SESSION>",
        authorizeRequestBody: {
          codeChallenge: validChallenge,
          codeChallengeMethod: "S256",
          callbackUrl: validCallback,
          organizationId: orgB.id,
          keyScope: "producer",
          projectSlug: "beta-project",
        },
      },
    });
    expect(mocks.createKey).not.toHaveBeenCalled();
  });

  it("stops without authorizing if the approved project is unavailable after switching organizations", async () => {
    mockMemberSession(orgA.id);
    mocks.refetch.mockResolvedValue({
      session: "<SESSION>",
      activeOrganizationId: orgB.id,
      organization: {
        ...orgB,
        projects: [{ id: "proj-other", name: "Other Project", slug: "other" }],
      },
    });

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        organizationId={orgB.id}
        projectSlug="beta-project"
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
      />,
    );

    expect(await screen.findByText("Beta Project")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Approve sign-in" }));

    expect(
      await screen.findByText(/approved project is unavailable/i),
    ).toBeTruthy();
    expect(mocks.switchScopes).toHaveBeenCalledTimes(1);
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.locationReplace).not.toHaveBeenCalled();
  });

  it("stops without authorizing if the organization switch does not take effect", async () => {
    mockMemberSession(orgA.id);
    mocks.refetch.mockResolvedValue({
      session: "<SESSION>",
      activeOrganizationId: orgA.id,
      organization: orgA,
    });

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        organizationId={orgB.id}
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    fireEvent.click(
      await screen.findByRole("button", { name: "Approve sign-in" }),
    );

    expect(await screen.findByText(/Could not switch/)).toBeTruthy();
    expect(mocks.switchScopes).toHaveBeenCalledTimes(1);
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.locationReplace).not.toHaveBeenCalled();
  });

  it("refuses an organization the account is not a member of", async () => {
    mockMemberSession(orgA.id);

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        organizationId="<ORG_C>"
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    expect(await screen.findByText(/not a member of/)).toBeTruthy();
    expect(screen.queryByText("<ORG_C>")).toBeNull();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();
  });

  it("refuses sign-in links that omit a PKCE code challenge", async () => {
    mockMemberSession(orgA.id);

    render(<CliCallback localCallbackUrl={validCallback} />);

    expect(await screen.findByText(/security parameters/i)).toBeTruthy();
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
    expect(mocks.locationReplace).not.toHaveBeenCalled();
  });

  it("authorizes a hooks PKCE code after confirmation", async () => {
    mockMemberSession(orgA.id);

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="hooks"
      />,
    );

    expect(
      await screen.findByRole("button", { name: "Approve sign-in" }),
    ).toBeTruthy();
    expect(screen.getByText("Approve hooks sign-in")).toBeTruthy();
    expect(screen.getByText("Organization-wide hooks access")).toBeTruthy();
    expect(screen.getByText("Default project")).toBeTruthy();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Approve sign-in" }));

    await waitFor(() => {
      expect(mocks.locationReplace).toHaveBeenCalledTimes(1);
    });

    expect(mocks.authorizeCode).toHaveBeenCalledWith({
      request: {
        gramSession: "<SESSION>",
        authorizeRequestBody: {
          codeChallenge: validChallenge,
          codeChallengeMethod: "S256",
          callbackUrl: validCallback,
          organizationId: orgA.id,
          keyScope: "hooks",
          projectSlug: "alpha-project",
        },
      },
    });
    expect(mocks.createKey).not.toHaveBeenCalled();
  });

  it("refuses hooks sign-in links that omit a PKCE code challenge", async () => {
    mockMemberSession(orgA.id);

    render(<CliCallback localCallbackUrl={validCallback} keyScope="hooks" />);

    expect(await screen.findByText(/Speakeasy hooks plugin/i)).toBeTruthy();
    expect(screen.queryByText(/Speakeasy CLI/i)).toBeNull();
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
    expect(mocks.locationReplace).not.toHaveBeenCalled();
  });

  it("refuses sign-in links with an unsupported key scope", async () => {
    mockMemberSession(orgA.id);

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="consumer"
      />,
    );

    expect(await screen.findByText(/unsupported access level/i)).toBeTruthy();
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
  });

  it("refuses non-loopback callback URLs", async () => {
    mockMemberSession(orgA.id);

    render(
      <CliCallback
        localCallbackUrl="https://attacker.example/callback"
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    expect(
      await screen.findByText(/localhost, 127\.0\.0\.1, or ::1/),
    ).toBeTruthy();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();
  });

  it("refuses sign-in confirmation when embedded in a frame", async () => {
    mockMemberSession(orgA.id);
    Object.defineProperty(window, "top", {
      configurable: true,
      value: {},
    });

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    expect(await screen.findByText(/inside another page/i)).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Approve sign-in" }),
    ).toBeNull();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
  });

  it("cancels without authorizing or redirecting", async () => {
    mockMemberSession(orgA.id);

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));

    expect(await screen.findByText("No access was granted")).toBeTruthy();
    expect(mocks.authorizeCode).not.toHaveBeenCalled();
    expect(mocks.createKey).not.toHaveBeenCalled();
    expect(mocks.switchScopes).not.toHaveBeenCalled();
    expect(mocks.locationReplace).not.toHaveBeenCalled();
  });

  it("prevents duplicate authorization requests while approval is in flight", async () => {
    mockMemberSession(orgA.id);
    let resolveAuthorize = (_val: {
      code: string;
      expiresIn: number;
      redirectUrl: string;
    }): void => {};
    mocks.authorizeCode.mockReturnValue(
      new Promise((resolve) => {
        resolveAuthorize = resolve;
      }),
    );

    render(
      <CliCallback
        localCallbackUrl={validCallback}
        codeChallenge={validChallenge}
        codeChallengeMethod="S256"
        keyScope="producer"
      />,
    );

    const approveButton = await screen.findByRole("button", {
      name: "Approve sign-in",
    });
    fireEvent.click(approveButton);
    fireEvent.click(approveButton);

    expect(mocks.authorizeCode).toHaveBeenCalledTimes(1);

    resolveAuthorize({
      code: "one-time-code",
      expiresIn: 300,
      redirectUrl:
        "http://127.0.0.1:5555/callback?code=one-time-code&state=cli-state-token",
    });

    await waitFor(() => {
      expect(mocks.locationReplace).toHaveBeenCalledTimes(1);
    });
  });
});
