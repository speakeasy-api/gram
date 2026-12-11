import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import type { UserSessionIssuerAuthorizationServerModeImpact } from "@gram/client/models/components/usersessionissuerauthorizationservermodeimpact.js";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AuthorizationServerModeDialog } from "./AuthorizationServerModeDialog";

const testState = vi.hoisted(() => ({
  mutate: vi.fn(),
  impact: {
    data: undefined as
      | UserSessionIssuerAuthorizationServerModeImpact
      | undefined,
    isSuccess: false,
    isError: false,
    fetchStatus: "idle" as "idle" | "fetching" | "paused",
  },
  impactRequests: [] as unknown[],
}));

vi.mock(
  "@gram/client/react-query/organizationUserSessionIssuerAuthorizationServerModeImpact.js",
  () => ({
    useOrganizationUserSessionIssuerAuthorizationServerModeImpact: (
      request: unknown,
    ) => {
      testState.impactRequests.push(request);
      return testState.impact;
    },
  }),
);

vi.mock(
  "@gram/client/react-query/setOrganizationUserSessionIssuerAuthorizationServerMode.js",
  () => ({
    useSetOrganizationUserSessionIssuerAuthorizationServerModeMutation: () => ({
      mutate: testState.mutate,
      isPending: false,
      isError: false,
    }),
  }),
);

vi.mock("./invalidateIssuers", () => ({ invalidateIssuers: vi.fn() }));

vi.mock("@gram/client/react-query/organizationUserSessionIssuer.js", () => ({
  setOrganizationUserSessionIssuerData: vi.fn(),
}));

vi.mock("@gram/client/react-query/workloadTokenEndpoints.js", () => ({
  invalidateAllWorkloadTokenEndpoints: vi.fn(),
}));

vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));

vi.mock("sonner", () => ({ toast: { success: vi.fn() } }));

const sharedURL = "https://auth.example.com/oauth/usi/issuer-1";

function issuer(overrides: Partial<UserSessionIssuer>): UserSessionIssuer {
  return {
    id: "issuer-1",
    slug: "workforce",
    projectId: "",
    authorizationServerMode: "endpoint",
    issuerUrlPinned: false,
    ...overrides,
  } as UserSessionIssuer;
}

function showImpact(
  overrides: Partial<UserSessionIssuerAuthorizationServerModeImpact>,
): void {
  testState.impact.data = impact(overrides);
  testState.impact.isSuccess = true;
}

function impact(
  overrides: Partial<UserSessionIssuerAuthorizationServerModeImpact>,
): UserSessionIssuerAuthorizationServerModeImpact {
  return {
    issuer: issuer({}),
    authorizationServerBefore: "https://app.example.com",
    authorizationServerAfter: sharedURL,
    changes: true,
    mcpServerCount: 3,
    reauthorizationSessionCount: 0,
    enterpriseManagedAuthConfigured: false,
    servesOrganizationGateway: false,
    ...overrides,
  };
}

beforeEach(() => {
  testState.mutate.mockReset();
  testState.impact = {
    data: undefined,
    isSuccess: false,
    isError: false,
    fetchStatus: "idle",
  };
  testState.impactRequests = [];
});

afterEach(() => {
  cleanup();
});

describe("AuthorizationServerModeDialog", () => {
  it("names the shared address and keeps clients signed in", () => {
    showImpact({ enterpriseManagedAuthConfigured: true });
    render(
      <AuthorizationServerModeDialog
        issuer={issuer({})}
        mode="shared"
        onClose={() => {}}
      />,
    );

    expect(
      screen.getByText("Switch workforce to a shared sign-in?"),
    ).toBeDefined();
    expect(
      screen.getByText(
        "Clients will sign in at https://auth.example.com/oauth/usi/issuer-1 instead of each MCP server's own address.",
      ),
    ).toBeDefined();
    expect(
      screen.getByText(
        /3 MCP servers are attached\. Clients that reach one over a private network keep signing in at its own address\./,
      ),
    ).toBeDefined();
    expect(
      screen.getByText("Clients signed in now stay signed in."),
    ).toBeDefined();
    expect(screen.getByText(/Enterprise Managed Auth/)).toBeDefined();
    expect(testState.impactRequests).toContainEqual({
      id: "issuer-1",
      authorizationServerMode: "shared",
    });

    fireEvent.click(screen.getByRole("button", { name: "Switch" }));
    expect(testState.mutate).toHaveBeenCalledWith({
      request: {
        setAuthorizationServerModeRequestBody: {
          id: "issuer-1",
          authorizationServerMode: "shared",
        },
      },
    });
  });

  it("says what stops working when leaving shared", () => {
    showImpact({
      issuer: issuer({
        authorizationServerMode: "shared",
        issuerUrlPinned: true,
      }),
      authorizationServerBefore: sharedURL,
      authorizationServerAfter: "https://app.example.com",
      reauthorizationSessionCount: 12,
      servesOrganizationGateway: true,
    });
    render(
      <AuthorizationServerModeDialog
        issuer={issuer({ authorizationServerMode: "shared" })}
        mode="endpoint"
        onClose={() => {}}
      />,
    );

    expect(
      screen.getByText("Switch workforce to one sign-in per MCP server?"),
    ).toBeDefined();
    expect(
      screen.getByText(
        "12 signed-in sessions must sign in again when their access expires.",
      ),
    ).toBeDefined();
    expect(
      screen.getByText(/the gateway's sign-in address changes too/),
    ).toBeDefined();
    expect(
      screen.getByText(/Assistants on the Kit runtime stop working/),
    ).toBeDefined();
    expect(
      screen.getByText(
        "Switching back later restores the same shared address.",
      ),
    ).toBeDefined();
    expect(screen.queryByText(/Enterprise Managed Auth/)).toBeNull();
  });

  it("leaves out lines that don't apply", () => {
    showImpact({
      issuer: issuer({ authorizationServerMode: "shared" }),
      authorizationServerBefore: sharedURL,
    });
    render(
      <AuthorizationServerModeDialog
        issuer={issuer({ authorizationServerMode: "shared" })}
        mode="endpoint"
        onClose={() => {}}
      />,
    );

    expect(screen.queryByText(/must sign in again/)).toBeNull();
    // Shown whenever it leaves shared, live workloads or not.
    expect(
      screen.getByText(/Workloads may need reconfiguration\./),
    ).toBeDefined();
    expect(
      screen.getByText(
        /Workloads using a token for all its MCP servers, including Claude Tag without a Resource, stop working at once\./,
      ),
    ).toBeDefined();
    expect(screen.queryByText(/Project Gateway/)).toBeNull();
    expect(screen.queryByText(/Switching back/)).toBeNull();
  });

  it("does not offer a switch that changes nothing", () => {
    showImpact({ changes: false });
    render(
      <AuthorizationServerModeDialog
        issuer={issuer({})}
        mode="shared"
        onClose={() => {}}
      />,
    );

    expect(
      screen.getByRole("button", { name: "Switch" }).hasAttribute("disabled"),
    ).toBe(true);
  });

  it.each([["shared_unavailable", /can't serve a shared sign-in/]] as const)(
    "blocks a switch the server would refuse (%s)",
    (reason, text) => {
      showImpact({ unavailableReason: reason, authorizationServerAfter: "" });
      render(
        <AuthorizationServerModeDialog
          issuer={issuer({})}
          mode="shared"
          onClose={() => {}}
        />,
      );

      expect(screen.getByText(text)).toBeDefined();
      expect(screen.queryByText(/Clients will sign in/)).toBeNull();
      expect(
        screen.getByRole("button", { name: "Switch" }).hasAttribute("disabled"),
      ).toBe(true);
    },
  );

  it("waits for a paused check instead of using cached numbers", () => {
    showImpact({});
    testState.impact.fetchStatus = "paused";
    render(
      <AuthorizationServerModeDialog
        issuer={issuer({})}
        mode="shared"
        onClose={() => {}}
      />,
    );

    expect(screen.getByText(/You're offline/)).toBeDefined();
    expect(
      screen.getByRole("button", { name: "Switch" }).hasAttribute("disabled"),
    ).toBe(true);
  });
});
