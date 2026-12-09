import { TooltipProvider } from "@/components/ui/Tooltip";
import type { ChallengeBucket } from "@gram/client/models/components/challengebucket.js";
import { cleanup, render, renderHook, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org" }),
}));
vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({ data: { members: [] } }),
}));
vi.mock("./useResourceLinkMaps", () => ({
  useResourceLinkMaps: () => ({
    projectMap: new Map(),
    toolsetMap: new Map(),
    mcpServerMap: new Map(),
  }),
}));
vi.mock("./ChallengesTab", () => ({
  OutcomeBadge: () => null,
}));
// The link's destination is the identity reference it was given.
vi.mock("@/components/identity-link", () => ({
  IdentityLink: ({
    identifier,
    children,
  }: {
    identifier: { urn: string } | null | undefined;
    children: ReactNode;
  }) =>
    identifier ? (
      <a href={`/identity/${identifier.urn}`}>{children}</a>
    ) : (
      <span>{children}</span>
    ),
}));

import { useChallengeRowColumns } from "./useChallengeRowColumns";

afterEach(cleanup);

const AGENT_ID = "00000000-0000-4000-8000-0000000000a1";
const WORKLOAD_URN = "workload:00000000-0000-4000-8000-0000000000b1:ci-runner";

function row(overrides: Partial<ChallengeBucket>): ChallengeBucket {
  return {
    id: "bucket-1",
    challengeCount: 1,
    challengeIds: ["bucket-1"],
    evaluatedGrantCount: 0,
    matchedGrantCount: 0,
    firstSeen: new Date(),
    lastSeen: new Date(),
    operation: "require",
    organizationId: "org",
    outcome: "deny",
    principalType: "user",
    principalUrn: "user:1",
    reason: "no_grants",
    scope: "mcp:connect",
    resourceKind: "mcp",
    resourceId: "server-1",
    roleSlugs: [],
    ...overrides,
  };
}

/** Renders the avatar and identity cells of one row. */
function renderIdentity(
  bucket: ChallengeBucket,
  agentsById: Map<string, { name: string }>,
) {
  const { result } = renderHook(() =>
    useChallengeRowColumns(
      undefined,
      undefined,
      undefined,
      undefined,
      undefined,
      agentsById,
    ),
  );
  const cell = (key: string) =>
    result.current.find((column) => column.key === key)?.render?.(bucket);
  render(
    <TooltipProvider>
      <div data-testid="avatar">{cell("avatar")}</div>
      <div data-testid="identity">{cell("identity")}</div>
    </TooltipProvider>,
  );
}

describe("useChallengeRowColumns identity", () => {
  it("names a workload after its agent and links to the agent", () => {
    renderIdentity(
      row({
        principalType: "workload",
        principalUrn: WORKLOAD_URN,
        agentId: AGENT_ID,
      }),
      new Map([[AGENT_ID, { name: "Release agent" }]]),
    );

    const link = screen.getByRole("link", { name: "Release agent" });
    expect(link.getAttribute("href")).toBe(`/identity/agent:${AGENT_ID}`);
    expect(screen.getByRole("img", { name: "Agent" })).toBeTruthy();
    expect(screen.getByTestId("identity").textContent).not.toContain(
      "workload:",
    );
    expect(screen.getByTestId("avatar").textContent).not.toContain("WO");
  });

  it("reads as an unknown agent when the workload's agent is gone", () => {
    renderIdentity(
      row({ principalType: "workload", principalUrn: WORKLOAD_URN }),
      new Map([[AGENT_ID, { name: "Release agent" }]]),
    );

    expect(screen.getByTestId("identity").textContent).toBe("Unknown agent");
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("opens the workload identifier from the keyboard on an unlinked row", async () => {
    renderIdentity(
      row({ principalType: "workload", principalUrn: WORKLOAD_URN }),
      new Map(),
    );

    const user = userEvent.setup();
    await user.tab();
    const label = screen.getByText("Unknown agent");
    expect(document.activeElement).toBe(label);
    expect(
      (await screen.findAllByText(`Signed in as workload ${WORKLOAD_URN}`))
        .length,
    ).toBeGreaterThan(0);
  });

  it("reads as an unknown agent when the reader cannot see the agent", () => {
    renderIdentity(
      row({
        principalType: "workload",
        principalUrn: WORKLOAD_URN,
        agentId: AGENT_ID,
      }),
      new Map(),
    );

    expect(screen.getByTestId("identity").textContent).toBe("Unknown agent");
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("keeps a person's email and link", () => {
    renderIdentity(
      row({
        principalType: "user",
        principalUrn: "user:1",
        userEmail: "person@example.test",
      }),
      new Map(),
    );

    const link = screen.getByRole("link", { name: "person@example.test" });
    expect(link.getAttribute("href")).toBe("/identity/user:1");
    expect(screen.getByTestId("avatar").textContent).toBe("PE");
  });

  it("keeps an API key unlinked", () => {
    renderIdentity(
      row({ principalType: "api_key", principalUrn: "api_key:key-1" }),
      new Map(),
    );

    expect(screen.getByTestId("identity").textContent).toBe("api_key:key-1");
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByRole("img", { name: "Agent" })).toBeNull();
  });
});
