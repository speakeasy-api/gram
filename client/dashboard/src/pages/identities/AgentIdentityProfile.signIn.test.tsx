import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ManagedAgent } from "@gram/client/models/components/managedagent.js";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { AgentIdentityProfile } from "./AgentIdentityProfile";

const mocks = vi.hoisted(() => ({
  signIn: {} as Record<string, unknown>,
  retry: vi.fn(),
}));

vi.mock("@/pages/agents/agentAdmissions", () => ({
  useAgentSignIn: () => mocks.signIn,
}));
vi.mock("@/routes", () => ({
  useRoutes: () => ({
    identities: { detail: { credentials: { href: () => "/credentials" } } },
  }),
}));
vi.mock("./IdentitySection", () => ({
  IdentitySection: ({ children }: { children: ReactNode }) => (
    <section>{children}</section>
  ),
}));
vi.mock("@/pages/agents/AgentFederatedAccess", () => ({
  AgentFederatedAccess: () => <p>This project&apos;s rules</p>,
}));
vi.mock("@/pages/agents/AgentAPIKeys", () => ({ AgentAPIKeys: () => null }));
vi.mock("@/pages/agents/credentials/SignInPath", () => ({
  SignInPath: () => null,
}));
vi.mock("./identityLocalTools", () => ({
  useShowLocalTools: () => [false, () => {}],
}));
vi.mock("@/pages/agents/AgentOwnership", () => ({}));
vi.mock("@/pages/agents/agent-admin", () => ({}));
vi.mock("./AgentMcpSignIn", () => ({}));
vi.mock("@/pages/agents/ManagedAgentSessions", () => ({}));
vi.mock("./AgentIdentityAccess", () => ({}));
vi.mock("./AgentCredentialAccess", () => ({}));
vi.mock("./AgentIdentityActivity", () => ({}));
vi.mock("./AgentChatSessions", () => ({}));
vi.mock("./AgentIssueKey", () => ({}));
vi.mock("./AgentIdentityUsage", () => ({}));
vi.mock("./IdentityPanel", () => ({}));
vi.mock("./IdentityToolLogs", () => ({}));
vi.mock("./LocalToolsSwitch", () => ({}));

beforeEach(() => {
  mocks.retry.mockReset();
});
afterEach(cleanup);

// Sign-in works through another project's rule; `browsed` is this project's read.
function elsewhere(browsed: Record<string, unknown>) {
  mocks.signIn = {
    state: "elsewhere",
    elsewhereProjects: ["project-a"],
    retry: mocks.retry,
    browsed: {
      admissions: [],
      isError: false,
      loaded: true,
      ...browsed,
    },
  };
  render(
    <MemoryRouter>
      <AgentIdentityProfile
        agent={{ id: "agent_a" } as ManagedAgent}
        section="sign-in"
        refresh={() => {}}
      />
    </MemoryRouter>,
  );
  expect(screen.getByText(/through a rule in project-a/)).toBeTruthy();
}

it("says this project's rules are still being read", () => {
  elsewhere({ loaded: false });
  expect(screen.getByText("Checking this project's rules…")).toBeTruthy();
  expect(screen.queryByText("This project's rules")).toBeNull();
});

it("offers a retry when this project's rules could not be read", () => {
  elsewhere({ loaded: false, isError: true });
  fireEvent.click(screen.getByRole("button", { name: "Try again" }));
  expect(mocks.retry).toHaveBeenCalledOnce();
  expect(screen.queryByText("This project's rules")).toBeNull();
});

it("manages this project's rules once they are read", () => {
  elsewhere({ admissions: [{ id: "rule_b" }] });
  expect(screen.getByText("This project's rules")).toBeTruthy();
});

it("adds nothing when this project has no rules", () => {
  elsewhere({});
  expect(screen.queryByText("This project's rules")).toBeNull();
  expect(screen.queryByText("Checking this project's rules…")).toBeNull();
  expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
});
