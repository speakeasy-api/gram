import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import type { Chat } from "@gram/client/models/components/chat.js";
import type { ChatMessage } from "@gram/client/models/components/chatmessage.js";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ChatDetailSheet } from "./ChatDetailPanel";

const state = vi.hoisted(() => ({
  chat: undefined as Chat | undefined,
  canReadSkills: true,
  searchMessages: [] as ChatMessage[],
  searchError: false,
  searchScanFailed: false,
}));

const messages: ChatMessage[] = [
  {
    id: "message-user",
    role: "user",
    content: "Summarize the open incidents",
    seq: 1,
    generation: 0,
    model: "",
    createdAt: new Date("2026-01-01T12:00:00Z"),
  },
  {
    id: "message-assistant",
    role: "assistant",
    content: "There are two open incidents.",
    seq: 2,
    generation: 0,
    model: "",
    createdAt: new Date("2026-01-01T12:00:05Z"),
  },
];

vi.mock("@/hooks/useAssistantsAvailability", () => ({
  useAssistantsAvailable: () => true,
}));
vi.mock("./useChatTranscript", () => ({
  useChatTranscript: () => ({
    chat: state.chat,
    messages,
    isLoading: false,
    isError: false,
    isForbidden: false,
    hasMoreBefore: false,
    hasMoreAfter: false,
    fetchOlder: vi.fn(),
    fetchNewer: vi.fn(),
    isFetchingOlder: false,
    isFetchingNewer: false,
    loadRest: vi.fn(),
    isLoadingRest: false,
  }),
}));

vi.mock("./useWindowedTranscript", () => ({
  useWindowedTranscript: (
    _chatId: string,
    enabled: boolean,
    request: { query?: string },
  ) => ({
    chat: undefined,
    messages: enabled && request.query ? state.searchMessages : [],
    gaps: new Set<number>(),
    hasMoreBefore: false,
    hasMoreAfter: false,
    loadBefore: vi.fn(),
    loadAfter: vi.fn(),
    loadAllBefore: vi.fn(),
    loadAllAfter: vi.fn(),
    loadGap: vi.fn(),
    loadAll: vi.fn(),
    loadingKey: null,
    isLoading: false,
    isScanning: false,
    scannedMessages: 0,
    totalMessages: 0,
    scanFailed: enabled && request.query ? state.searchScanFailed : false,
    isError: enabled && request.query ? state.searchError : false,
    isForbidden: false,
  }),
}));

vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({
    data: {
      members: [
        { id: "gram-user-1", email: "ada@example.com", name: "Ada Lovelace" },
      ],
    },
  }),
}));

vi.mock("@gram/client/react-query/searchLogs.js", () => ({
  useSearchLogsMutation: () => ({
    mutate: vi.fn(),
    data: undefined,
    isPending: false,
    error: null,
  }),
}));

vi.mock("@gram/client/react-query/riskListResults.js", () => ({
  useRiskListResults: () => ({ data: { results: [] } }),
}));

vi.mock("@gram/client/react-query/chatSetPinned.js", () => ({
  useChatSetPinnedMutation: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@gram/client/react-query/listChats.js", () => ({
  invalidateAllListChats: vi.fn(),
}));

vi.mock("@gram/client/react-query/listChatSessionLinks.js", () => ({
  useListChatSessionLinks: () => ({ data: { links: [] } }),
}));

vi.mock("@gram/client/react-query/summarizeChat.js", () => ({
  useSummarizeChatMutation: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string) => scope === "skill:read" && state.canReadSkills,
    hasAnyScope: () => false,
    hasAllScopes: () => false,
    isLoading: false,
    grants: [],
    error: null,
  }),
}));

vi.mock("@/contexts/Auth", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/contexts/Auth")>()),
  useIsPlatformAdmin: () => false,
  useProject: () => ({ id: "project-1" }),
  useSession: () => ({
    // Distinct from the chat owner so the owner resolves to the member name
    // instead of collapsing to "You".
    user: { id: "gram-user-viewer", email: "viewer@example.com" },
  }),
}));

// The agent is in the inventory the reader may read, so it links. The viewer
// owns it, so its sessions' tool calls are theirs to read without log:read.
vi.mock("@/hooks/useReadableAgents", () => ({
  useReadableAgents: () => ({
    data: [{ id: "agent-1", ownerUserId: "gram-user-viewer" }],
    isError: false,
  }),
}));

vi.mock("@/components/ui/Tooltip", () => ({
  SimpleTooltip: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  Tooltip: ({ children }: { children: React.ReactNode }) => <>{children}</>,
  TooltipTrigger: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  TooltipContent: () => null,
}));

// Layout has no viewport in happy-dom: make every virtual row visible.
vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: ({ count }: { count: number }) => ({
    getVirtualItems: () =>
      Array.from({ length: count }, (_, index) => ({
        index,
        key: index,
        start: index * 72,
      })),
    getTotalSize: () => count * 72,
    measureElement: vi.fn(),
    scrollToIndex: vi.fn(),
  }),
}));

vi.mock("@/pages/security/useDismissFinding", () => ({
  useDismissFinding: () => ({ dismiss: vi.fn() }),
}));

vi.mock("@/elements", async () => {
  const { ToolUI, ToolUIGroup } =
    await import("@/elements/components/ui/tool-ui");
  return { ToolUI, ToolUIGroup, MessageContent: () => null };
});

function makeChat(overrides: Partial<Chat>): Chat {
  return {
    id: "chat-1",
    title: "Triage incidents",
    contentParts: [],
    createdAt: new Date("2026-01-01T12:00:00Z"),
    updatedAt: new Date("2026-01-01T12:01:00Z"),
    lastMessageTimestamp: new Date("2026-01-01T12:01:00Z"),
    generation: 0,
    maxGeneration: 0,
    hasMoreAfter: false,
    hasMoreBefore: false,
    messages,
    numMessages: messages.length,
    // chat.load reports an empty owner rather than omitting it.
    userId: "",
    externalUserId: "",
    ...overrides,
  };
}

function renderPanel(chat: Chat) {
  state.chat = chat;
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <ChatDetailSheet
          chatId={chat.id}
          onClose={vi.fn<() => void>()}
          onDelete={vi.fn<(chatId: string) => void>()}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

/** Opens the "Session details" popover and returns its content. */
function openSessionDetails(): HTMLElement {
  fireEvent.click(screen.getByRole("button", { name: /Details/ }));
  return screen.getByText("Session details").parentElement!;
}

/** The name on the user turn's header in the transcript. */
function userTurnName(): string | null {
  // Both turn headers style their name the same way, and the assistant's
  // reads "Assistant": the other one is the user's.
  const assistantName = screen.getByText("Assistant", { selector: "span" });
  const userName = Array.from(document.body.querySelectorAll("span")).find(
    (element) =>
      element !== assistantName &&
      element.className === assistantName.className,
  );
  return userName?.textContent ?? null;
}

function expectAgentLink(name: string) {
  const links = screen.getAllByRole("link", { name });
  expect(links.length).toBeGreaterThan(0);
  for (const link of links) {
    expect(link.getAttribute("href")).toContain(
      encodeURIComponent("agent:agent-1"),
    );
  }
}

describe("ChatDetailSheet session actor", () => {
  afterEach(() => {
    cleanup();
    state.chat = undefined;
    state.canReadSkills = true;
  });

  it("shows findings for observed skill versions outside the transcript", () => {
    renderPanel(
      makeChat({
        skillFindings: [
          {
            skillId: "skill-1",
            skillName: "runbook",
            skillVersionId: "version-1",
            ruleId: "prompt_injection",
            description: "Attempts to override instructions.",
            confidence: 0.95,
          },
        ],
      }),
    );
    fireEvent.click(screen.getByText(/Possible prompt injection in skills/));
    expect(screen.getByText("runbook")).toBeDefined();
    expect(screen.getByText(/can be self-reported/)).toBeDefined();
    expect(
      screen.getByText(/Version version-1 · prompt_injection · 95% confidence/),
    ).toBeDefined();
    expect(
      screen.getByText("Attempts to override instructions."),
    ).toBeDefined();
  });

  it("keeps the transcript available when the skill lookup fails", () => {
    renderPanel(makeChat({ skillFindingsUnavailable: true }));
    expect(
      screen.getByText(/Skill scan findings are temporarily unavailable/),
    ).toBeDefined();
    expect(screen.getByText("Assistant", { selector: "span" })).toBeDefined();
  });

  it("hides cached findings when the viewer loses skill access", () => {
    state.canReadSkills = false;
    renderPanel(
      makeChat({
        skillFindings: [
          {
            skillId: "skill-1",
            skillName: "runbook",
            skillVersionId: "version-1",
            ruleId: "prompt_injection",
            description: "Attempts to override instructions.",
            confidence: 0.95,
          },
        ],
      }),
    );
    expect(
      screen.queryByText(/Possible prompt injection in skills/),
    ).toBeNull();
    expect(screen.queryByText("runbook")).toBeNull();
  });

  it("omits the warning without skill findings", () => {
    renderPanel(makeChat({ skillFindings: [] }));
    expect(
      screen.queryByText(/Possible prompt injection in skills/),
    ).toBeNull();
  });

  it("shows the full chat id with a copy button at the top", () => {
    const writeText = vi.fn();
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });
    try {
      renderPanel(makeChat({ id: "chat_01HXQ1P84WV3S9J7Z52DKVE7NE" }));

      expect(screen.getByText("chat_01HXQ1P84WV3S9J7Z52DKVE7NE")).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Copy chat ID" }));
      expect(writeText).toHaveBeenCalledWith("chat_01HXQ1P84WV3S9J7Z52DKVE7NE");
    } finally {
      if (original) Object.defineProperty(navigator, "clipboard", original);
      else Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("names the agent and no person on an agent session that reports nobody", () => {
    renderPanel(makeChat({ agentId: "agent-1", agentName: "Release bot" }));

    expectAgentLink("Release bot");
    expect(screen.queryByText("on behalf of")).toBeNull();

    const details = openSessionDetails();
    expect(within(details).getByText("Agent")).toBeTruthy();
    expect(within(details).queryByText("On behalf of")).toBeNull();
    expect(within(details).queryByText("User")).toBeNull();

    // The user turn carries a neutral label, not a person.
    expect(userTurnName()).toBe("User");
    expect(document.body.textContent).not.toMatch(/anonymous/i);
  });

  it("names the person behind an agent session that reports one", () => {
    renderPanel(
      makeChat({
        agentId: "agent-1",
        agentName: "Release bot",
        userId: "gram-user-1",
      }),
    );

    expectAgentLink("Release bot");
    expect(screen.getByText("on behalf of")).toBeTruthy();

    const details = openSessionDetails();
    expect(within(details).getByText("Agent")).toBeTruthy();
    expect(within(details).getByText("On behalf of")).toBeTruthy();
    expect(within(details).getByText("Ada Lovelace")).toBeTruthy();

    expect(userTurnName()).toBe("Ada Lovelace");
  });

  it("keeps a hosted assistant session acting for its person", () => {
    renderPanel(
      makeChat({
        assistantId: "assistant-1",
        assistantName: "Helper",
        assistantAgentId: "agent-1",
        userId: "gram-user-1",
      }),
    );

    expectAgentLink("Helper");
    expect(screen.getByText("on behalf of")).toBeTruthy();

    const details = openSessionDetails();
    expect(within(details).getByText("Agent")).toBeTruthy();
    expect(within(details).getByText("On behalf of")).toBeTruthy();
    expect(within(details).getByText("Ada Lovelace")).toBeTruthy();

    expect(userTurnName()).toBe("Ada Lovelace");
  });

  it("keeps a person's own session naming them", () => {
    renderPanel(makeChat({ userId: "gram-user-1" }));

    expect(screen.queryByText("on behalf of")).toBeNull();

    const details = openSessionDetails();
    expect(within(details).queryByText("Agent")).toBeNull();
    expect(within(details).getByText("User")).toBeTruthy();
    expect(within(details).getByText("Ada Lovelace")).toBeTruthy();

    expect(userTurnName()).toBe("Ada Lovelace");
  });
});

describe("ChatDetailSheet tool calls without log:read", () => {
  afterEach(() => {
    cleanup();
    state.chat = undefined;
    state.canReadSkills = true;
  });

  /**
   * Whether the panel reads the session's tool calls: the count row in
   * Session details and the Actions menu's Tool calls view share one gate.
   */
  function offersToolCalls(): boolean {
    return within(openSessionDetails()).queryByText("Tool calls") !== null;
  }

  it("offers the Tool calls view on the viewer's own session", () => {
    renderPanel(makeChat({ userId: "gram-user-viewer" }));
    expect(offersToolCalls()).toBe(true);
  });

  it("offers it on a session driven by an agent the viewer owns", () => {
    renderPanel(makeChat({ agentId: "agent-1", agentName: "Release bot" }));
    expect(offersToolCalls()).toBe(true);
  });

  it("withholds it on another member's session", () => {
    renderPanel(makeChat({ userId: "gram-user-1" }));
    expect(offersToolCalls()).toBe(false);
  });
});

describe("ChatDetailSheet session cost", () => {
  afterEach(() => {
    cleanup();
    state.chat = undefined;
    state.canReadSkills = true;
  });

  it("shows unknown cost, not $0, for a session that used tokens but reports no cost", () => {
    // Codex and OpenClaw report tokens alone; their missing cost arrives as 0.
    renderPanel(makeChat({ totalCost: 0, totalTokens: 1200 }));

    expect(screen.queryByText("$0.00")).toBeNull();
    // The details trigger reads a dash where the cost would be.
    expect(screen.getByLabelText("Unknown cost").textContent).toBe("—");

    fireEvent.click(screen.getByRole("button", { name: /tokens/ }));
    const details = screen.getByText("Session details").parentElement!;
    expect(
      within(details).getByText(
        "Unknown cost: this agent doesn't report cost.",
      ),
    ).toBeTruthy();
    // The Total cost row reads a dash too, not "unknown".
    expect(within(details).queryByText("unknown")).toBeNull();
  });

  it("shows the cost a session reports", () => {
    renderPanel(makeChat({ totalCost: 0.42, totalTokens: 1200 }));

    expect(screen.getAllByText("$0.42").length).toBeGreaterThan(0);
    expect(screen.queryByLabelText("Unknown cost")).toBeNull();
  });
});

describe("ChatDetailSheet search", () => {
  afterEach(() => {
    cleanup();
    state.chat = undefined;
    state.canReadSkills = true;
    state.searchMessages = [];
    state.searchError = false;
    state.searchScanFailed = false;
  });

  it("keeps the matches found so far and marks the count incomplete when the search stops early", async () => {
    state.searchMessages = messages;
    state.searchError = true;
    state.searchScanFailed = true;
    renderPanel(makeChat({}));

    fireEvent.change(screen.getByPlaceholderText("Search this conversation…"), {
      target: { value: "incidents" },
    });

    expect(await screen.findByLabelText("Search stopped early")).toBeTruthy();
    expect(screen.getByText("1/2")).toBeTruthy();
  });

  it("shows no warning while a search completes", async () => {
    state.searchMessages = messages;
    renderPanel(makeChat({}));

    fireEvent.change(screen.getByPlaceholderText("Search this conversation…"), {
      target: { value: "incidents" },
    });

    expect(await screen.findByText("1/2")).toBeTruthy();
    expect(screen.queryByLabelText("Search stopped early")).toBeNull();
  });

  it("shows no warning when only a context load failed after a complete scan", async () => {
    state.searchMessages = messages;
    state.searchError = true;
    renderPanel(makeChat({}));

    fireEvent.change(screen.getByPlaceholderText("Search this conversation…"), {
      target: { value: "incidents" },
    });

    expect(await screen.findByText("1/2")).toBeTruthy();
    expect(screen.queryByLabelText("Search stopped early")).toBeNull();
  });
});
