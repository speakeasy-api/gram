import type { ChallengeBucket } from "@gram/client/models/components/challengebucket.js";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  mutate: vi.fn(),
  agents: [] as { id: string; name: string }[],
}));

vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock("@gram/client/react-query/roles.js", () => ({
  useRoles: () => ({ data: { roles: [] } }),
}));
vi.mock("@gram/client/react-query/challenges.js", () => ({
  useChallenges: () => ({ data: undefined, isPending: true, isError: false }),
  invalidateAllChallenges: vi.fn(),
}));
vi.mock("@gram/client/react-query/challengeBuckets.js", () => ({
  invalidateAllChallengeBuckets: vi.fn(),
}));
vi.mock("@gram/client/react-query/resolveChallenge.js", () => ({
  useResolveChallengeMutation: () => ({
    mutate: state.mutate,
    isPending: false,
  }),
}));
vi.mock("@/hooks/useScopeCatalogue", () => ({
  useScopeCatalogue: () => ({
    catalogue: new Map(),
    isLoading: false,
    isError: false,
  }),
}));
vi.mock("@/hooks/useReadableAgents", () => ({
  useReadableAgents: () => ({ data: state.agents, isError: false }),
}));
vi.mock("@/components/identity-link", () => ({
  IdentityLink: ({ children }: { children: ReactNode }) => (
    <span>{children}</span>
  ),
  ViewUserProfileLink: ({
    identifier,
    label,
  }: {
    identifier: { urn: string };
    label: string;
  }) => <a href={`/identity/${identifier.urn}`}>{label}</a>,
}));

import { GrantDrawer } from "./GrantDrawer";

afterEach(cleanup);
beforeEach(() => {
  state.mutate.mockReset();
  state.agents = [];
});

const AGENT_ID = "00000000-0000-4000-8000-0000000000a1";
const WORKLOAD_URN = "workload:00000000-0000-4000-8000-0000000000b1:ci-runner";

function challenge(overrides: Partial<ChallengeBucket>): ChallengeBucket {
  return {
    id: "bucket-1",
    challengeCount: 1,
    challengeIds: ["challenge-1"],
    evaluatedGrantCount: 0,
    matchedGrantCount: 0,
    firstSeen: new Date(),
    lastSeen: new Date(),
    operation: "require",
    organizationId: "org",
    outcome: "deny",
    principalType: "workload",
    principalUrn: WORKLOAD_URN,
    reason: "no_grants",
    scope: "mcp:connect",
    resourceKind: "mcp",
    resourceId: "server-1",
    roleSlugs: [],
    ...overrides,
  };
}

function renderDrawer(bucket: ChallengeBucket) {
  render(
    <GrantDrawer
      open
      onOpenChange={() => {}}
      challenge={bucket}
      challengeIds={bucket.challengeIds}
      onCreateNew={() => {}}
    />,
  );
}

describe("GrantDrawer for a workload", () => {
  it("names the agent and points to the agent's access, never assigning a role", () => {
    state.agents = [{ id: AGENT_ID, name: "Release agent" }];
    renderDrawer(challenge({ agentId: AGENT_ID }));

    const dialog = screen.getByRole("dialog");
    expect(dialog.textContent).toContain("Release agent");
    expect(dialog.textContent).not.toContain("workload:");
    expect(
      screen
        .getByRole("link", { name: "Manage agent access" })
        .getAttribute("href"),
    ).toBe(`/identity/agent:${AGENT_ID}`);
    expect(screen.queryByText("Create new role")).toBeNull();
    expect(screen.queryByText("Add to existing role")).toBeNull();
  });

  it("dismisses the challenge against the principal that was refused", () => {
    state.agents = [{ id: AGENT_ID, name: "Release agent" }];
    renderDrawer(challenge({ agentId: AGENT_ID }));

    fireEvent.click(screen.getByRole("button", { name: "Dismiss challenge" }));

    expect(state.mutate).toHaveBeenCalledTimes(1);
    const form = state.mutate.mock.calls[0]?.[0].request.resolveChallengeForm;
    expect(form.resolutionType).toBe("dismissed");
    expect(form.principalUrn).toBe(WORKLOAD_URN);
    expect(form.roleSlug).toBeUndefined();
  });

  it("reads as an unknown agent when the workload's agent is gone", () => {
    renderDrawer(challenge({}));

    const dialog = screen.getByRole("dialog");
    expect(dialog.textContent).toContain("Unknown agent");
    expect(dialog.textContent).not.toContain("workload:");
    expect(screen.queryByRole("link", { name: "Manage agent access" })).toBe(
      null,
    );
  });
});

describe("GrantDrawer for a person", () => {
  it("names the person and offers role assignment", () => {
    renderDrawer(
      challenge({
        principalType: "user",
        principalUrn: "user:1",
        userEmail: "person@example.test",
      }),
    );

    const dialog = screen.getByRole("dialog");
    expect(dialog.textContent).toContain("person@example.test");
    expect(screen.getByText("Create new role")).toBeTruthy();
    expect(screen.queryByRole("link", { name: "Manage agent access" })).toBe(
      null,
    );
  });
});
