import { cleanup, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ClaudeTagSessionCheck } from "./ClaudeTagSessionCheck";
import {
  isSignInFromThisSetup,
  savedSignInRule,
  type SignInRule,
} from "./claudeTagSignIn";
import type { SetupAgent } from "./setupInstructions";

type ChatsRequest = {
  agentId?: string;
  source?: string;
  limit?: number;
  gramProject?: string;
};
type ChatsOptions = { enabled?: boolean };
type ChatsResult = {
  isSuccess?: boolean;
  isError?: boolean;
  data?: { chats: { agentId?: string }[] };
};

const mocks = vi.hoisted(() => ({
  listSessions: vi.fn(),
  listChats: vi.fn(),
  canReadAll: vi.fn(),
}));

const browsedProject = {
  id: "project_browsed",
  slug: "browsed-project",
  name: "Browsed",
};
const otherProject = {
  id: "project_other",
  slug: "other-project",
  name: "Other",
};

vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({
    id: "org_example",
    projects: [browsedProject, otherProject],
  }),
  useProject: () => browsedProject,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSdkClient: () => ({ agents: { listSessions: mocks.listSessions } }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    can: (check: { scope: string; resourceId: string }) =>
      mocks.canReadAll(check),
  }),
}));
vi.mock("@/routes", () => ({
  useRoutes: (overrides?: { projectSlug?: string }) => ({
    agentSessions: {
      href: () => `/${overrides?.projectSlug ?? "current"}/agent-sessions`,
    },
  }),
}));
vi.mock("@gram/client/react-query/listChats.js", () => ({
  useListChats: (
    request: ChatsRequest,
    _security: unknown,
    options: ChatsOptions,
  ) => mocks.listChats(request, options),
}));

/** The read for this agent's conversations, as opposed to the project's. */
const isLinkedRead = (request: ChatsRequest) => !!request.agentId;

/** What each of the two conversation reads answers. */
function answerChats(answers: {
  linked: ChatsResult;
  arriving: ChatsResult;
}): void {
  mocks.listChats.mockImplementation(
    (request: ChatsRequest, options: ChatsOptions) => {
      if (options.enabled === false) return { isSuccess: false };
      return isLinkedRead(request) ? answers.linked : answers.arriving;
    },
  );
}
const found = (chats: { agentId?: string }[]): ChatsResult => ({
  isSuccess: true,
  data: { chats },
});

const requests = (linked: boolean): [ChatsRequest, ChatsOptions][] =>
  (mocks.listChats.mock.calls as [ChatsRequest, ChatsOptions][]).filter(
    ([request]) => isLinkedRead(request) === linked,
  );

const agent: SetupAgent = {
  id: "agent_example",
  projectId: browsedProject.id,
  canEdit: true,
  canAuthorize: true,
};
const rule: SignInRule = { subject: "org_example_subject", matchKind: "exact" };

/** A sign-in made after the step opened, by the platform the rule admits. */
const claudeSignIn = () => ({
  id: "session_example",
  subjectKind: "workload",
  workloadSubject: rule.subject,
  createdAt: new Date(Date.now() + 60_000),
});
const signedIn = () =>
  mocks.listSessions.mockResolvedValue({
    result: { items: [claudeSignIn()] },
  });

function renderCheck(
  overrides: Partial<SetupAgent> = {},
  signInRule: SignInRule | null = rule,
  pollMs?: number,
) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <ClaudeTagSessionCheck
          agent={{ ...agent, ...overrides }}
          signInRule={signInRule}
          pollMs={pollMs}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const WARNING = "Some Claude Tag conversations are not linked to an agent";
const NOTE = "Why no conversation may be listed yet";
const linkedRow = "Conversation listed under this agent";
const signInRow = "New Claude Tag sign-in";
const status = (row: string, word: string) =>
  screen.getByRole("status", { name: `${row}: ${word}` });

afterEach(cleanup);
beforeEach(() => {
  vi.clearAllMocks();
  mocks.canReadAll.mockReturnValue(true);
  mocks.listSessions.mockResolvedValue({ result: { items: [] } });
  answerChats({ linked: found([]), arriving: found([]) });
});

describe("a sign-in from this setup", () => {
  const since = new Date("2026-01-02T00:00:00Z");
  const before = new Date("2026-01-01T00:00:00Z");
  const after = new Date("2026-01-03T00:00:00Z");
  const matching = {
    subjectKind: "workload",
    workloadSubject: rule.subject,
    createdAt: after,
  };

  it("is the platform's own, under the saved rule, after the step opened", () => {
    expect(isSignInFromThisSetup(matching, rule, since)).toBe(true);
  });

  it("is not one from before the step opened", () => {
    expect(
      isSignInFromThisSetup({ ...matching, createdAt: before }, rule, since),
    ).toBe(false);
  });

  it("is not one from before that was used again since", () => {
    // Last use is recorded only every few minutes, so it is not read at all.
    const reused = { ...matching, createdAt: before, lastUsedAt: after };
    expect(isSignInFromThisSetup(reused, rule, since)).toBe(false);
  });

  it("is not the agent signing in by itself", () => {
    expect(
      isSignInFromThisSetup({ ...matching, subjectKind: "agent" }, rule, since),
    ).toBe(false);
  });

  it("is not another platform that signs in as the same agent", () => {
    expect(
      isSignInFromThisSetup(
        { ...matching, workloadSubject: "another_platform_subject" },
        rule,
        since,
      ),
    ).toBe(false);
  });

  it("matches a rule that ends in a star by what comes before it", () => {
    const wildcard: SignInRule = {
      subject: "org_example_subject/*",
      matchKind: "wildcard",
    };
    expect(
      isSignInFromThisSetup(
        { ...matching, workloadSubject: "org_example_subject/channel" },
        wildcard,
        since,
      ),
    ).toBe(true);
    expect(
      isSignInFromThisSetup(
        { ...matching, workloadSubject: "org_other_subject/channel" },
        wildcard,
        since,
      ),
    ).toBe(false);
  });
});

it("confirms a conversation listed under the agent and says nothing more", async () => {
  signedIn();
  answerChats({
    linked: found([{ agentId: agent.id }]),
    arriving: found([{ agentId: agent.id }]),
  });
  renderCheck();

  expect(status(linkedRow, "Confirmed")).toBeTruthy();
  expect(
    await screen.findByRole("status", { name: `${signInRow}: Confirmed` }),
  ).toBeTruthy();
  expect(screen.queryByText(WARNING)).toBeNull();
  expect(screen.queryByText(NOTE)).toBeNull();
});

it("asks only for this agent's Claude Tag conversations, in the agent's project", () => {
  renderCheck();
  const [request, options] = requests(true)[0]!;
  expect(request).toMatchObject({
    agentId: agent.id,
    source: "claude-tag",
    limit: 1,
    gramProject: browsedProject.slug,
  });
  expect(options.enabled).toBe(true);
});

it("does not confirm a sign-in the agent made before this step, or by itself", async () => {
  mocks.listSessions.mockResolvedValue({
    result: {
      items: [
        { ...claudeSignIn(), createdAt: new Date("2026-01-01T00:00:00Z") },
        { ...claudeSignIn(), subjectKind: "agent" },
      ],
    },
  });
  renderCheck();

  expect(
    await screen.findByRole("status", { name: `${signInRow}: Waiting` }),
  ).toBeTruthy();
});

it("reports unlinked conversations as the project's, without judging this setup", async () => {
  signedIn();
  answerChats({
    linked: found([]),
    arriving: found([{}, { agentId: "agent_other" }]),
  });
  renderCheck();

  expect(await screen.findByText(WARNING)).toBeTruthy();
  expect(screen.getByText(/reached\s+the Browsed project/)).toBeTruthy();
  expect(
    screen.getByText(/does not\s+say whether your test arrived/),
  ).toBeTruthy();
  expect(screen.queryByText(/not at fault/)).toBeNull();
  expect(screen.queryByText(/needs changing/)).toBeNull();
  // The agent's own check is still unanswered, and the sign-in still stands.
  expect(status(linkedRow, "Waiting")).toBeTruthy();
  expect(
    await screen.findByRole("status", { name: `${signInRow}: Confirmed` }),
  ).toBeTruthy();
  expect(
    screen.getByRole("link", { name: "Agent Sessions" }).getAttribute("href"),
  ).toBe(`/${browsedProject.slug}/agent-sessions`);
});

it("keeps what it saw when newer conversations push it off the page", async () => {
  answerChats({ linked: found([]), arriving: found([{}]) });
  const view = renderCheck();
  expect(await screen.findByText(WARNING)).toBeTruthy();

  answerChats({
    linked: found([]),
    arriving: found([{ agentId: "agent_other" }]),
  });
  view.rerender(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <ClaudeTagSessionCheck agent={agent} signInRule={rule} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(screen.getByText(WARNING)).toBeTruthy();
});

it("reads the whole page the list allows when looking for unlinked conversations", () => {
  renderCheck();
  expect(requests(false)[0]![0]).toMatchObject({
    source: "claude-tag",
    limit: 100,
  });
});

it("keeps waiting when the only conversations arriving belong to another agent", () => {
  answerChats({
    linked: found([]),
    arriving: found([{ agentId: "agent_other" }]),
  });
  renderCheck();

  expect(screen.queryByText(WARNING)).toBeNull();
  expect(status(linkedRow, "Waiting")).toBeTruthy();
});

it("watches the project the agent is bound to, not the one being browsed", async () => {
  answerChats({ linked: found([]), arriving: found([{}]) });
  renderCheck({ projectId: otherProject.id });

  expect(requests(true)[0]![0].gramProject).toBe(otherProject.slug);
  expect(requests(false)[0]![0].gramProject).toBe(otherProject.slug);
  expect(mocks.canReadAll).toHaveBeenCalledWith(
    expect.objectContaining({
      scope: "chat:read",
      resourceId: otherProject.id,
    }),
  );
  expect(await screen.findByText(/reached\s+the Other project/)).toBeTruthy();
  // The link opens the sessions of the project that was watched.
  expect(
    screen.getByRole("link", { name: "Agent Sessions" }).getAttribute("href"),
  ).toBe(`/${otherProject.slug}/agent-sessions`);
  expect(screen.getByText(/for the Other project/)).toBeTruthy();
});

it("names the browsed project for an agent bound to none", () => {
  renderCheck({ projectId: undefined });
  expect(requests(true)[0]![0].gramProject).toBe(browsedProject.slug);
  expect(
    screen.getByText(/under this agent in the Browsed project/),
  ).toBeTruthy();
});

it("does not check conversations in a project the viewer cannot open", () => {
  renderCheck({ projectId: "project_hidden" });

  expect(status(linkedRow, "No access")).toBeTruthy();
  expect(screen.getByText(/a project you cannot open/)).toBeTruthy();
  for (const [, options] of mocks.listChats.mock.calls) {
    expect((options as ChatsOptions).enabled).toBe(false);
  }
});

it("does not ask about other people's conversations without permission to read them", () => {
  mocks.canReadAll.mockReturnValue(false);
  // What the narrowed list would hand back: the viewer's own conversations.
  mocks.listChats.mockImplementation((request: ChatsRequest) =>
    found(isLinkedRead(request) ? [] : [{}]),
  );
  renderCheck();

  expect(screen.queryByText(WARNING)).toBeNull();
  // Nothing is said before Claude has signed in at all.
  expect(screen.queryByText(NOTE)).toBeNull();
  // An editor of the agent may still watch for its own conversations.
  expect(status(linkedRow, "Waiting")).toBeTruthy();
  for (const [, options] of requests(false)) {
    expect(options.enabled).toBe(false);
  }
});

it("explains the likely reason, without claiming to see it, once Claude signed in", async () => {
  mocks.canReadAll.mockReturnValue(false);
  signedIn();
  renderCheck();

  expect(await screen.findByText(NOTE)).toBeTruthy();
  expect(screen.queryByText(WARNING)).toBeNull();
  expect(status(linkedRow, "Waiting")).toBeTruthy();
});

it("falls back to the likely reason when the project's conversations cannot be read", async () => {
  signedIn();
  answerChats({ linked: found([]), arriving: { isError: true } });
  renderCheck();

  expect(await screen.findByText(NOTE)).toBeTruthy();
  expect(screen.queryByText(WARNING)).toBeNull();
});

it("says the viewer cannot see the agent's conversations instead of waiting forever", () => {
  mocks.canReadAll.mockReturnValue(false);
  renderCheck({ canEdit: false });

  expect(status(linkedRow, "No access")).toBeTruthy();
  expect(screen.getByText(/Seeing this needs permission to view/)).toBeTruthy();
  expect(screen.queryByText(WARNING)).toBeNull();
  for (const [, options] of mocks.listChats.mock.calls) {
    expect((options as ChatsOptions).enabled).toBe(false);
  }
});

it("does not request sign-ins from an editor who may not manage them", () => {
  renderCheck({ canAuthorize: false });

  expect(mocks.listSessions).not.toHaveBeenCalled();
  expect(status(signInRow, "No access")).toBeTruthy();
  // The conversation check is its own permission and carries on.
  expect(status(linkedRow, "Waiting")).toBeTruthy();
});

it("reports a failed read as a failure, not as nothing arriving", async () => {
  mocks.listSessions.mockRejectedValue(new Error("refused"));
  mocks.listChats.mockReturnValue({ isError: true, isSuccess: false });
  renderCheck();

  expect(status(linkedRow, "Couldn't check")).toBeTruthy();
  expect(
    await screen.findByRole("status", { name: `${signInRow}: Couldn't check` }),
  ).toBeTruthy();
  expect(screen.queryByText(WARNING)).toBeNull();
});

it("does not check sign-ins when no rule for Claude is known", async () => {
  signedIn();
  renderCheck({}, null);

  expect(status(signInRow, "Not checked")).toBeTruthy();
  expect(
    screen.getByText(/can't check this automatically for this agent/),
  ).toBeTruthy();
  // Any reply, an error included, is not proof: the tools are.
  expect(
    screen.getByText(/Claude listed or used tools from this agent's MCP/),
  ).toBeTruthy();
  expect(screen.queryByText(/if Claude answers/i)).toBeNull();
  // No advice to change the agent's rules.
  expect(screen.queryByText(/remove/i)).toBeNull();
  expect(mocks.listSessions).not.toHaveBeenCalled();
  // The conversation check does not depend on the rule.
  expect(status(linkedRow, "Waiting")).toBeTruthy();
});

it("waits for a matching sign-in, then confirms it", async () => {
  renderCheck({}, rule, 20);
  expect(
    await screen.findByRole("status", { name: `${signInRow}: Waiting` }),
  ).toBeTruthy();
  expect(screen.queryByText(/The setup works/)).toBeNull();

  // Claude signs in under the rule while the step is open.
  signedIn();
  expect(
    await screen.findByRole("status", { name: `${signInRow}: Confirmed` }),
  ).toBeTruthy();
  expect(
    screen.getByText(/A Claude Tag sign-in matched this agent's rule/),
  ).toBeTruthy();
});

it("says what it is looking for while waiting, and what it saw once confirmed", async () => {
  const view = renderCheck();
  expect(
    await screen.findByRole("status", { name: `${signInRow}: Waiting` }),
  ).toBeTruthy();
  expect(
    screen.getByText(
      /Waiting for a Claude Tag sign-in that matches this agent's rule/,
    ),
  ).toBeTruthy();
  expect(
    screen.getByText(/does not show here until it signs in again/),
  ).toBeTruthy();
  expect(
    screen.getByText(/Looking for a Claude Tag conversation/),
  ).toBeTruthy();
  expect(screen.queryByText(/The setup works/)).toBeNull();
  expect(screen.queryByText(/is listed under this agent/)).toBeNull();
  view.unmount();

  signedIn();
  answerChats({
    linked: found([{ agentId: agent.id }]),
    arriving: found([]),
  });
  renderCheck();
  expect(await screen.findByText(/The setup works/)).toBeTruthy();
  expect(screen.getByText(/is listed under this agent/)).toBeTruthy();
  expect(screen.queryByText(/Looking for/)).toBeNull();
  // The sign-in list re-resolves through current rules, so it is not
  // evidence of which agent Claude signed in as.
  expect(screen.queryByText(/signed in as this agent/)).toBeNull();
});

it("reads on when a full page of sign-ins is all newer than the step", async () => {
  const unrelated = Array.from({ length: 100 }, (_, index) => ({
    ...claudeSignIn(),
    id: `session_other_${index}`,
    workloadSubject: "another_platform_subject",
  }));
  mocks.listSessions.mockImplementation(async (request: { cursor?: string }) =>
    request.cursor === "next"
      ? { result: { items: [claudeSignIn()] } }
      : { result: { items: unrelated, nextCursor: "next" } },
  );
  renderCheck();

  expect(
    await screen.findByRole("status", { name: `${signInRow}: Confirmed` }),
  ).toBeTruthy();
  expect(mocks.listSessions).toHaveBeenCalledTimes(2);
});

it("stops reading once a page reaches sign-ins from before the step", async () => {
  mocks.listSessions.mockResolvedValue({
    result: {
      items: [
        { ...claudeSignIn(), createdAt: new Date("2026-01-01T00:00:00Z") },
      ],
      nextCursor: "next",
    },
  });
  renderCheck();

  expect(
    await screen.findByRole("status", { name: `${signInRow}: Waiting` }),
  ).toBeTruthy();
  expect(mocks.listSessions).toHaveBeenCalledTimes(1);
});

it("keeps both confirmations when a later read comes back empty", async () => {
  signedIn();
  answerChats({ linked: found([{ agentId: agent.id }]), arriving: found([]) });
  const view = renderCheck();
  expect(
    await screen.findByRole("status", { name: `${signInRow}: Confirmed` }),
  ).toBeTruthy();
  expect(status(linkedRow, "Confirmed")).toBeTruthy();

  // The conversation was deleted, or the sign-in revoked, since.
  mocks.listSessions.mockResolvedValue({ result: { items: [] } });
  answerChats({ linked: found([]), arriving: found([]) });
  view.rerender(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <ClaudeTagSessionCheck agent={agent} signInRule={rule} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  expect(status(signInRow, "Confirmed")).toBeTruthy();
  expect(status(linkedRow, "Confirmed")).toBeTruthy();
  // Nothing is read again once it is settled.
  const [, options] = requests(true).at(-1)!;
  expect(options.enabled).toBe(false);
});

describe("the rule sign-ins are matched against", () => {
  const issuer = "https://issuer.example";
  const held = { issuer, subject: rule.subject, matchKind: "exact" };

  it("is the saved one for this platform", () => {
    expect(savedSignInRule(issuer, held)).toEqual(rule);
    expect(savedSignInRule(issuer, { ...held, matchKind: "wildcard" })).toEqual(
      { subject: rule.subject, matchKind: "wildcard" },
    );
  });

  it("is none when nothing is saved, or what is saved is another platform's", () => {
    expect(savedSignInRule(issuer, null)).toBeNull();
    expect(
      savedSignInRule(issuer, { ...held, issuer: "https://other.example" }),
    ).toBeNull();
    expect(savedSignInRule(issuer, { ...held, subject: "" })).toBeNull();
  });
});
