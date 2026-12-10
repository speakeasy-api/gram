import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AuthTarget } from "./authTarget";
import { McpSignInField } from "./McpSignInField";

const testState = vi.hoisted(() => ({
  impact: {
    data: undefined as
      | {
          authorizationServerChanges: boolean;
          candidateIssuer?: { issuerUrl?: string };
        }
      | undefined,
    isFetching: false,
    isError: false,
  },
  impactRequests: [] as unknown[],
}));

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({
    children,
  }: {
    children: ReactNode | ((props: { disabled: boolean }) => ReactNode);
  }) => (
    <>
      {typeof children === "function"
        ? children({ disabled: false })
        : children}
    </>
  ),
}));

// The real select is a Radix popover; a native one keeps the test on the
// field's save flow.
vi.mock("@/components/mcp-sign-in-select", () => ({
  McpSignInSelect: ({
    issuers,
    value,
    onValueChange,
    ariaLabel,
  }: {
    issuers: UserSessionIssuer[];
    value: string;
    onValueChange: (value: string) => void;
    ariaLabel?: string;
  }) => (
    <select
      aria-label={ariaLabel}
      value={value}
      onChange={(event) => onValueChange(event.target.value)}
    >
      <option value="">None</option>
      {issuers.map((issuer) => (
        <option key={issuer.id} value={issuer.id}>
          {issuer.slug}
        </option>
      ))}
    </select>
  ),
}));

vi.mock("@gram/client/react-query/userSessionIssuerAttachImpact.js", () => ({
  useUserSessionIssuerAttachImpact: (request: unknown) => {
    testState.impactRequests.push(request);
    return testState.impact;
  },
}));

vi.mock("@gram/client/react-query/mcpServerUsageImpact.js", () => ({
  useMcpServerUsageImpact: (
    _request: unknown,
    _security: unknown,
    options?: { enabled?: boolean },
  ) =>
    options?.enabled === false
      ? {
          data: undefined,
          isFetching: false,
          isPending: true,
          isError: false,
          fetchStatus: "idle",
        }
      : {
          data: {
            serverName: "Example server",
            signInRequired: true,
            sharedSignIn: true,
            activeConnectionCount: 3,
            activeSubjectCount: 2,
            sharedConnectionCount: 1,
            subjects: [
              {
                subjectUrn: "user:alice",
                subjectType: "user",
                displayName: "Alice",
                connectionCount: 2,
                clientNames: ["Cursor"],
                sharedSignIn: false,
              },
              {
                subjectUrn: "user:bob",
                subjectType: "user",
                email: "bob@example.com",
                connectionCount: 1,
                clientNames: [],
                sharedSignIn: true,
              },
            ],
            subjectsTruncated: false,
          },
          isFetching: false,
          isPending: false,
          isError: false,
          fetchStatus: "idle",
        },
}));

vi.mock("@gram/client/react-query/userSessionIssuer.js", () => ({
  invalidateAllUserSessionIssuer: vi.fn(),
}));

vi.mock("@gram/client/react-query/userSessionIssuers.js", () => ({
  invalidateAllUserSessionIssuers: vi.fn(),
}));

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
// The settings link beside the picker needs only an address.
vi.mock("@/routes", () => ({
  useRoutes: () => ({
    mcpSessions: {
      provider: { settings: { href: (id: string) => `/sessions/${id}` } },
    },
  }),
}));

function issuer(
  id: string,
  overrides: Partial<UserSessionIssuer> = {},
): UserSessionIssuer {
  return {
    id,
    slug: id,
    authnChallengeMode: "interactive",
    authorizationServerMode: "endpoint",
    clientIdMetadataAdmissionMode: "open",
    dynamicClientRegistrationAdmissionMode: "enabled",
    sessionDurationHours: 24,
    useAuthenticationHost: false,
    issuerUrlPinned: false,
    allowedRedirectHosts: [],
    organizationId: "org-1",
    projectId: "project-1",
    createdAt: new Date(0),
    updatedAt: new Date(0),
    ...overrides,
  };
}

const link = vi.fn<(userSessionIssuerId: string) => Promise<void>>();

function renderField(
  currentIssuerId: string | null,
  mcpServerId?: string,
  label?: string,
  onPendingChange?: (pendingIssuerId: string | null) => void,
): void {
  const target: AuthTarget = {
    mcpServerId,
    slug: "server",
    projectId: "project-1",
    permissionResourceId: "toolset-1",
    attachImpactTarget: { toolsetId: "toolset-1" },
    supportsOrganizationIssuers: true,
    userSessionIssuerId: currentIssuerId,
    linkUserSessionIssuer: link,
    invalidate: vi.fn(async () => {}),
  };
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <McpSignInField
          target={target}
          issuers={[
            issuer("current", {
              sessionDurationHours: 45 * 24,
              sessionInactivityTimeoutSeconds: 7 * 24 * 3600,
            }),
            issuer("candidate"),
          ]}
          isLoading={false}
          isError={false}
          label={label}
          onPendingChange={onPendingChange}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function chooseCandidateAndSave(): void {
  fireEvent.change(screen.getByRole("combobox", { name: "MCP sign-in" }), {
    target: { value: "candidate" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
}

beforeEach(() => {
  link.mockReset();
  link.mockResolvedValue(undefined);
  testState.impact = { data: undefined, isFetching: false, isError: false };
  testState.impactRequests = [];
});

afterEach(() => {
  cleanup();
});

describe("McpSignInField", () => {
  it("reports an MCP sign-in picked but not saved, and clears it when the pick is undone", () => {
    const onPendingChange = vi.fn<(pendingIssuerId: string | null) => void>();
    renderField("current", undefined, undefined, onPendingChange);
    expect(onPendingChange).toHaveBeenLastCalledWith(null);

    const picker = screen.getByRole("combobox", { name: "MCP sign-in" });
    fireEvent.change(picker, { target: { value: "candidate" } });
    expect(onPendingChange).toHaveBeenLastCalledWith("candidate");

    fireEvent.change(picker, { target: { value: "current" } });
    expect(onPendingChange).toHaveBeenLastCalledWith(null);
  });

  function renderControlled(props: {
    currentIssuerId: string;
    issuers: UserSessionIssuer[];
    isError?: boolean;
    invalidate?: () => Promise<void>;
    onPendingChange: (pendingIssuerId: string | null) => void;
  }) {
    const queryClient = new QueryClient();
    const ui = (p: typeof props) => (
      <QueryClientProvider client={queryClient}>
        <MemoryRouter>
          <McpSignInField
            target={{
              slug: "server",
              projectId: "project-1",
              permissionResourceId: "toolset-1",
              attachImpactTarget: { toolsetId: "toolset-1" },
              supportsOrganizationIssuers: true,
              userSessionIssuerId: p.currentIssuerId,
              linkUserSessionIssuer: link,
              invalidate: p.invalidate ?? vi.fn(async () => {}),
            }}
            issuers={p.issuers}
            isLoading={false}
            isError={p.isError ?? false}
            onPendingChange={p.onPendingChange}
          />
        </MemoryRouter>
      </QueryClientProvider>
    );
    const result = render(ui(props));
    return {
      rerender: (next: Partial<typeof props>) =>
        result.rerender(ui({ ...props, ...next })),
    };
  }

  it("keeps a confirmed change pending until the server's data shows it", async () => {
    const onPendingChange = vi.fn<(pendingIssuerId: string | null) => void>();
    let finishRefetch = () => {};
    const invalidate = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          finishRefetch = resolve;
        }),
    );
    const issuers = [issuer("current"), issuer("candidate")];
    const { rerender } = renderControlled({
      currentIssuerId: "current",
      issuers,
      invalidate,
      onPendingChange,
    });

    chooseCandidateAndSave();
    fireEvent.click(screen.getByRole("button", { name: "Change MCP sign-in" }));
    await waitFor(() => expect(invalidate).toHaveBeenCalled());

    // Saved, but the refetch is still out: the old MCP sign-in's settings
    // stay locked, and the confirmation stays open while it finishes.
    expect(onPendingChange).toHaveBeenLastCalledWith("candidate");
    expect(screen.getByText("Change MCP sign-in?")).toBeDefined();

    finishRefetch();
    rerender({ currentIssuerId: "candidate" });
    await waitFor(() => expect(onPendingChange).toHaveBeenLastCalledWith(null));
  });

  it.each([
    ["is gone from a refreshed list", { issuers: [issuer("current")] }],
    ["can't be shown because the list failed", { isError: true }],
  ])("drops a pick that %s", (_name, next) => {
    const onPendingChange = vi.fn<(pendingIssuerId: string | null) => void>();
    const { rerender } = renderControlled({
      currentIssuerId: "current",
      issuers: [issuer("current"), issuer("candidate")],
      onPendingChange,
    });
    fireEvent.change(screen.getByRole("combobox", { name: "MCP sign-in" }), {
      target: { value: "candidate" },
    });
    expect(onPendingChange).toHaveBeenLastCalledWith("candidate");

    rerender(next);
    expect(onPendingChange).toHaveBeenLastCalledWith(null);
    expect(screen.queryByRole("button", { name: "Save" })).toBeNull();
  });

  it("doesn't reopen a confirmation for a dropped pick when another is picked", () => {
    const onPendingChange = vi.fn<(pendingIssuerId: string | null) => void>();
    const { rerender } = renderControlled({
      currentIssuerId: "current",
      issuers: [issuer("current"), issuer("candidate")],
      onPendingChange,
    });
    chooseCandidateAndSave();
    expect(screen.getByText("Change MCP sign-in?")).toBeDefined();

    // The pick disappears while its confirmation is open.
    rerender({ issuers: [issuer("current")] });
    expect(screen.queryByText("Change MCP sign-in?")).toBeNull();

    rerender({ issuers: [issuer("current"), issuer("third")] });
    fireEvent.change(screen.getByRole("combobox", { name: "MCP sign-in" }), {
      target: { value: "third" },
    });
    expect(onPendingChange).toHaveBeenLastCalledWith("third");
    expect(screen.queryByText("Change MCP sign-in?")).toBeNull();
    expect(screen.getByRole("button", { name: "Save" })).toBeDefined();
  });

  it("shows the chosen MCP sign-in's session length read-only and links to its settings", () => {
    renderField("current");

    expect(screen.queryByLabelText("Session length")).toBeNull();
    expect(
      screen.getByText(
        "New MCP sessions end after 1 week without a token refresh, and last at most 45 days.",
      ),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Open MCP sign-in settings" })
        .getAttribute("href"),
    ).toBe("/sessions/current");

    // Before Save, the row describes the MCP sign-in being chosen.
    fireEvent.change(screen.getByRole("combobox", { name: "MCP sign-in" }), {
      target: { value: "candidate" },
    });
    expect(
      screen.getByText(
        "New MCP sessions last at most 1 day, with no inactivity timeout.",
      ),
    ).toBeTruthy();
    expect(
      screen
        .getByRole("link", { name: "Open MCP sign-in settings" })
        .getAttribute("href"),
    ).toBe("/sessions/candidate");
  });

  it.each([
    [undefined, "MCP sign-in"],
    ["Used by this server", "Used by this server"],
  ])("names the picker after its row (%s)", (label, name) => {
    renderField("current", undefined, label);
    expect(screen.getByText(name)).toBeTruthy();
    expect(screen.getByRole("combobox", { name })).toBeTruthy();
  });

  it("confirms before replacing an issuer and names the new authorization server", async () => {
    testState.impact.data = {
      authorizationServerChanges: true,
      candidateIssuer: { issuerUrl: "https://app.example.com/oauth/usi/x" },
    };
    renderField("current");

    chooseCandidateAndSave();

    expect(screen.getByText("Change MCP sign-in?")).toBeDefined();
    expect(link).not.toHaveBeenCalled();
    expect(testState.impactRequests).toContainEqual({
      toolsetId: "toolset-1",
      userSessionIssuerId: "candidate",
    });
    expect(
      screen.getByText(
        /different authorization server, https:\/\/app\.example\.com\/oauth\/usi\/x/,
      ),
    ).toBeDefined();

    fireEvent.click(
      screen.getByRole("button", {
        name: "Change MCP sign-in",
      }),
    );
    await waitFor(() => expect(link).toHaveBeenCalledWith("candidate"));
  });

  it("says when clients keep the same authorization server", () => {
    testState.impact.data = { authorizationServerChanges: false };
    renderField("current");

    chooseCandidateAndSave();

    expect(
      screen.getByText("Clients keep using the same authorization server."),
    ).toBeDefined();
  });

  it("still lets the change through when the impact check fails", async () => {
    testState.impact.isError = true;
    renderField("current");

    chooseCandidateAndSave();

    expect(screen.getByText(/Couldn't check whether/)).toBeDefined();
    fireEvent.click(
      screen.getByRole("button", {
        name: "Change MCP sign-in",
      }),
    );
    await waitFor(() => expect(link).toHaveBeenCalledWith("candidate"));
  });

  it("confirms before a first issuer starts requiring sign-in", async () => {
    testState.impact.data = {
      authorizationServerChanges: true,
      candidateIssuer: { issuerUrl: "https://app.example.com/oauth/usi/x" },
    };
    renderField(null);

    chooseCandidateAndSave();

    expect(screen.getByText("Require sign-in for this server?")).toBeDefined();
    expect(
      screen.getByText(
        "Clients will sign in through the shared authorization server, https://app.example.com/oauth/usi/x.",
      ),
    ).toBeDefined();
    expect(link).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Require sign-in" }));
    await waitFor(() => expect(link).toHaveBeenCalledWith("candidate"));
  });

  it("waits for a refreshed preview before confirming", () => {
    testState.impact.data = { authorizationServerChanges: false };
    testState.impact.isFetching = true;
    renderField("current");

    chooseCandidateAndSave();

    expect(
      screen
        .getByRole("button", { name: "Change MCP sign-in" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  it("lists who is connected to an MCP server and waits for its name", async () => {
    testState.impact.data = { authorizationServerChanges: false };
    renderField("current", "mcp-server-1");

    chooseCandidateAndSave();

    expect(
      screen.getByText(/3 active connections from 2 callers/),
    ).toBeDefined();
    expect(screen.getByText("Alice")).toBeDefined();
    expect(screen.getByText("bob@example.com")).toBeDefined();
    // The row badge, and the note explaining it.
    expect(screen.getAllByText("Shared sign-in")).toHaveLength(2);
    const confirm = screen.getByRole("button", {
      name: "Change MCP sign-in",
    });
    expect(confirm.hasAttribute("disabled")).toBe(true);

    fireEvent.change(screen.getByLabelText("Type the server name to confirm"), {
      target: { value: "Example server" },
    });
    fireEvent.click(confirm);
    await waitFor(() => expect(link).toHaveBeenCalledWith("candidate"));
  });
});
