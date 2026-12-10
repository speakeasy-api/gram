import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";
import Channels from "./Channels";
import { POLL_INTERVAL_MS, SNAPSHOT_INTERVAL_MS } from "./useChannels";
import {
  channelsRequest,
  ChannelsRequestError,
  type ChannelsProject,
  type ChannelMessage,
  type ChannelsSnapshot,
} from "./api";
import type { FeatureFlagResult } from "@/hooks/useFeatureFlag";

vi.mock("./api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./api")>()),
  channelsRequest: vi.fn(),
}));
const selected = vi.hoisted(() => ({
  orgId: "test-org",
  orgSlug: "test-org",
  projectId: "project-1",
  projectSlug: "test-project",
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: selected.orgId, slug: selected.orgSlug }),
  useProject: () => ({ id: selected.projectId, slug: selected.projectSlug }),
  useUser: () => ({ id: "identity-1", email: "avery@example.test" }),
}));
const rollout = vi.hoisted(() => ({
  flag: { status: "enabled" } as FeatureFlagResult,
}));
vi.mock("@/hooks/useFeatureFlag", () => ({
  useFeatureFlag: () => rollout.flag,
}));

vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({
    data: {
      members: [
        { id: "identity-1", name: "Avery Quinn", email: "avery@example.test" },
        {
          id: "identity-2",
          name: "Jordan Blake",
          email: "jordan@example.test",
        },
      ],
    },
  }),
}));
vi.mock("@/components/page-templates", () => {
  const Wrapper = ({ children }: { children: ReactNode }) => (
    <div>{children}</div>
  );
  return { FullBleedPage: Wrapper };
});

const access = vi.hoisted(() => ({ allowed: true, hasScope: vi.fn() }));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    hasScope: (scope: string, resourceId: string, projectId: string) => {
      access.hasScope(scope, resourceId, projectId);
      return access.allowed;
    },
  }),
}));
const target = { organizationSlug: "test-org", projectSlug: "test-project" };
const request = vi.mocked(channelsRequest);
const online = "2099-01-01T00:00:00Z";
const SESSION = "session-1";
let snapshot: ChannelsSnapshot;
/**
 * Messages the server holds but does not put in the snapshot's tail, so the
 * page has to ask for them a page at a time.
 */
let archive: ChannelMessage[];
const HISTORY_PAGE = 50;

function newClient() {
  return new QueryClient({
    // Match the application's error-boundary defaults: Channels handles its
    // own failures instead of letting a background request replace the route.
    defaultOptions: {
      queries: { retry: false, throwOnError: true },
      mutations: { retry: false, throwOnError: true },
    },
  });
}

function page(client: QueryClient, thread: string | null, open = true) {
  const search = thread ? `?thread=${thread}` : "";
  return (
    <QueryClientProvider client={client}>
      <TooltipProvider>
        <MemoryRouter initialEntries={[`/org/project/channels${search}`]}>
          {open ? <Channels /> : null}
        </MemoryRouter>
      </TooltipProvider>
    </QueryClientProvider>
  );
}

function mount(thread: string | null = "thread-1", client = newClient()) {
  return render(page(client, thread));
}

/** The session the server opens or reclaims for the signed-in account. */
function withBrowserSession() {
  snapshot.instances[SESSION] = {
    id: SESSION,
    subjectId: "identity-1",
    label: "avery on dashboard",
    note: "",
    origin: "dashboard",
    expiresAt: online,
  };
}

/** Everything the server holds, oldest first: the archive plus the tail. */
function all(): ChannelMessage[] {
  return [...archive, ...snapshot.messages].sort((a, b) => a.id - b.id);
}

/**
 * Stands in for the server's bounded operations: the snapshot carries a tail,
 * `channels_read` carries what arrived after a cursor, and `channels_history`
 * pages one conversation backwards.
 */
async function respond(
  _project: ChannelsProject,
  operation?: string,
  args?: Record<string, unknown>,
): Promise<unknown> {
  if (operation === "channels_dashboard_session")
    return {
      instanceId: SESSION,
      label: "avery on dashboard",
      note: "",
      expiresAt: online,
    };
  if (operation === "channels_create_thread")
    return { id: "thread-2", title: "New topic" };
  if (operation === "channels_dm")
    return {
      id: "dm-1",
      title: "Direct message",
      participants: ["identity-1", "identity-2"],
      instanceIds: [SESSION, "instance-2"],
    };
  if (operation === "channels_post")
    return { id: 2, threadId: "thread-1", text: "sent" };
  if (operation === "channels_read") {
    const cursor = (args?.cursor as number | undefined) ?? 0;
    const after = all().filter((message) => message.id > cursor);
    return {
      messages: after,
      cursor: after[after.length - 1]?.id ?? cursor,
      hasMore: false,
    };
  }
  if (operation === "channels_history") {
    const threadId = args?.threadId as string;
    const before = args?.before as number | undefined;
    const limit = (args?.limit as number | undefined) ?? HISTORY_PAGE;
    const eligible = all().filter(
      (message) =>
        message.threadId === threadId &&
        (before === undefined || message.id < before),
    );
    const page = eligible.slice(Math.max(0, eligible.length - limit));
    const hasMore = page.length < eligible.length;
    return {
      messages: page,
      cursor: page[page.length - 1]?.id ?? 0,
      hasMore,
      ...(hasMore ? { nextBefore: page[0]!.id } : {}),
    };
  }
  return snapshot;
}

function operations(): string[] {
  return request.mock.calls
    .map((call) => call[1])
    .filter((operation): operation is string => typeof operation === "string");
}

function composer(): HTMLTextAreaElement {
  return screen.getByRole("textbox", {
    name: "Message",
  }) as HTMLTextAreaElement;
}

/** Queries scoped to one region: a conversation's title, preview and body all
 * legitimately show the same words. */
function inConversation() {
  return within(screen.getByLabelText("Thread messages"));
}
function inList() {
  return within(screen.getByLabelText("Conversations"));
}
function openConversation(title: RegExp) {
  fireEvent.click(inList().getByRole("button", { name: title }));
}

/** A conversation longer than the snapshot's tail, so paging is required. */
function withLongHistory(count: number) {
  archive = Array.from({ length: count }, (_, index) => ({
    id: index + 1,
    threadId: "thread-1",
    instanceId: "instance-2",
    subjectId: "identity-2",
    text: `Earlier ${index + 1}`,
    createdAt: "2026-01-01T00:00:00Z",
  }));
  snapshot.messages = [
    {
      id: count + 1,
      threadId: "thread-1",
      instanceId: "instance-2",
      subjectId: "identity-2",
      text: "Newest in the tail",
      createdAt: "2026-01-01T09:00:00Z",
    },
  ];
  snapshot.hasMore = true;
  snapshot.cursor = count + 1;
}

/** Gives the message list a measurable geometry jsdom does not provide. */
function measure(
  pane: HTMLElement,
  height: { value: number },
  clientHeight: number,
) {
  Object.defineProperties(pane, {
    scrollHeight: { configurable: true, get: () => height.value },
    clientHeight: { configurable: true, value: clientHeight },
  });
}

function historyCalls(): Record<string, unknown>[] {
  return request.mock.calls
    .filter((call) => call[1] === "channels_history")
    .map((call) => call[2] as Record<string, unknown>);
}

function readCursors(): unknown[] {
  return request.mock.calls
    .filter((call) => call[1] === "channels_read")
    .map((call) => (call[2] as { cursor?: unknown }).cursor);
}

beforeEach(() => {
  localStorage.clear();
  access.allowed = true;
  access.hasScope.mockClear();
  selected.orgId = "test-org";
  selected.orgSlug = "test-org";
  selected.projectId = "project-1";
  selected.projectSlug = "test-project";
  rollout.flag = { status: "enabled" };
  archive = [];
  snapshot = {
    enabled: true,
    instances: {
      "instance-2": {
        id: "instance-2",
        subjectId: "identity-2",
        label: "claude on laptop",
        note: "Reviewing the deploy",
        expiresAt: online,
      },
    },
    threads: { "thread-1": { id: "thread-1", title: "Planning" } },
    messages: [
      {
        id: 1,
        instanceId: "instance-2",
        subjectId: "identity-2",
        threadId: "thread-1",
        text: '<img src=x onerror="alert(1)"> [link](javascript:alert(1))',
        createdAt: "2026-01-01T00:00:00Z",
      },
    ],
    hasMore: false,
    preferences: { followed: [], muted: [] },
    viewer: { canConnect: true, canReadAll: false, canAdmin: false },
    cursor: 1,
  };
  request.mockReset();
  request.mockImplementation(respond);
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("Channels", () => {
  it.each(["disabled", "missing", "error", "loading"] as const)(
    "shows no conversations or settings and makes no requests while the rollout flag is %s",
    async (status) => {
      rollout.flag = { status };
      mount();
      await act(async () => {});
      expect(request).not.toHaveBeenCalled();
      expect(screen.queryByRole("textbox", { name: "Message" })).toBeNull();
      expect(
        screen.queryByRole("button", { name: /Channels settings/ }),
      ).toBeNull();
    },
  );

  it("opens the account's browser session on the first message, then reuses it", async () => {
    vi.useFakeTimers();
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(screen.getByRole("heading", { name: /Planning/ })).toBeDefined();
    expect(operations()).not.toContain("channels_dashboard_session");

    fireEvent.change(composer(), { target: { value: "Ready to review" } });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });

    // The session is named by the server from the account; the dashboard asks
    // for it without proposing an identity of its own.
    expect(request).toHaveBeenCalledWith(target, "channels_dashboard_session", {
      leaseSeconds: 300,
    });
    expect(request).toHaveBeenCalledWith(
      target,
      "channels_post",
      expect.objectContaining({
        instanceId: SESSION,
        threadId: "thread-1",
        text: "Ready to review",
        idempotencyKey: expect.any(String),
      }),
    );
    expect(composer().value).toBe("");

    // The snapshot has not confirmed the session yet, and must not have to:
    // the lease the server just issued is what the next send speaks through.
    fireEvent.change(composer(), { target: { value: "Straight after" } });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(
      operations().filter(
        (operation) => operation === "channels_dashboard_session",
      ),
    ).toHaveLength(1);

    // Once the session is visible in the snapshot, sending reuses it.
    withBrowserSession();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    // A browser session is a person reading along, not an agent in the rail.
    expect(screen.getAllByText("Reading along: You").length).toBeGreaterThan(0);
    fireEvent.change(composer(), { target: { value: "Second message" } });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(
      operations().filter(
        (operation) => operation === "channels_dashboard_session",
      ),
    ).toHaveLength(1);
  });

  it("opens on Home with what arrived, not on a conversation nobody chose", async () => {
    vi.useFakeTimers();
    // A wide window, where Home sits beside the list.
    vi.stubGlobal(
      "matchMedia",
      (query: string) =>
        ({ matches: true, media: query }) as unknown as MediaQueryList,
    );
    snapshot.threads["thread-2"] = { id: "thread-2", title: "Implementation" };
    snapshot.messages.push({
      id: 2,
      threadId: "thread-2",
      instanceId: "instance-2",
      subjectId: "identity-2",
      text: "Latest activity",
      createdAt: "2026-01-02T00:00:00Z",
    });
    mount(null);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(screen.queryByRole("textbox", { name: "Message" })).toBeNull();
    expect(
      screen
        .getByRole("button", { name: /^Home/ })
        .getAttribute("aria-current"),
    ).toBe("page");
    fireEvent.click(
      screen.getByRole("button", { name: "Open Implementation" }),
    );
    expect(
      screen.getByRole("heading", { name: /Implementation/ }),
    ).toBeDefined();
  });

  it("shows an administrator whose own access is withheld only what they can change", async () => {
    vi.useFakeTimers();
    // The server answers such an administrator with configuration only.
    snapshot.viewer = { canConnect: false, canReadAll: false, canAdmin: true };
    snapshot.grants = {
      "identity-1": { canConnect: false, canReadAll: false },
    };
    snapshot.threads = {};
    snapshot.messages = [];
    snapshot.instances = {};
    mount(null);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS * 2);
    });

    expect(
      screen.getByRole("heading", { name: "You can't take part in Channels" }),
    ).toBeDefined();
    expect(screen.queryByRole("textbox", { name: "Message" })).toBeNull();
    expect(screen.queryByRole("button", { name: /New thread/ })).toBeNull();
    // Reads would be refused, so none are attempted.
    expect(operations()).not.toContain("channels_read");
    expect(operations()).not.toContain("channels_dashboard_session");
  });

  it("lets an administrator take part as soon as their own exception is removed", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: false, canReadAll: false, canAdmin: true };
    snapshot.grants = {
      "identity-1": { canConnect: false, canReadAll: false },
    };
    const full = { ...snapshot, messages: [...snapshot.messages] };
    snapshot.threads = {};
    snapshot.messages = [];
    mount(null);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });

    // The change answers with the message-free settings view; the board's
    // conversations arrive with the refresh that follows it.
    const after = {
      ...full,
      grants: {},
      viewer: { canConnect: true, canReadAll: false, canAdmin: true },
    };
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined) return after;
      if (operation === "channels_admin")
        return { ...after, threads: {}, messages: [], instances: {} };
      return respond(project, operation, args);
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Open Channels settings" }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Remove" }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(request).toHaveBeenCalledWith(target, "channels_admin", {
      subjectId: "identity-1",
      remove: true,
      settingsOnly: true,
    });
    expect(
      screen.queryByRole("heading", {
        name: "You can't take part in Channels",
        hidden: true,
      }),
    ).toBeNull();
    const list = within(
      screen.getByRole("navigation", { name: "Conversations", hidden: true }),
    );
    fireEvent.click(
      list.getByRole("button", { name: /Planning/, hidden: true }),
    );
    expect(
      screen.getByRole("textbox", { name: "Message", hidden: true }),
    ).toHaveProperty("disabled", false);
  });

  it("clears what was on screen as soon as an administrator turns Channels off", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(inConversation().getByText(/onerror/)).toBeDefined();

    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined) return new Promise(() => {});
      if (operation === "channels_admin")
        return {
          ...snapshot,
          enabled: false,
          threads: {},
          messages: [],
          instances: {},
        };
      return respond(project, operation, args);
    });
    fireEvent.click(screen.getByRole("button", { name: "Channels settings" }));
    fireEvent.click(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(
      screen.getByRole("heading", {
        name: "Bring people and agents into one conversation",
        hidden: true,
      }),
    ).toBeDefined();
    expect(screen.queryByText(/onerror/)).toBeNull();
  });

  it("lets an administrator manage Channels when its messages cannot be opened", async () => {
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "channels storage unavailable: message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings")
        return { ...snapshot, threads: {}, messages: [], instances: {} };
      if (operation === "channels_admin")
        return { ...snapshot, enabled: false, threads: {}, messages: [] };
      return respond(project, operation, args);
    });
    mount();
    const settings = await screen.findByRole("button", {
      name: "Channels settings",
    });
    await waitFor(() => expect(settings.hasAttribute("disabled")).toBe(false));
    expect(screen.queryByText(/onerror/)).toBeNull();

    fireEvent.click(settings);
    fireEvent.click(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    );
    await waitFor(() =>
      expect(
        request.mock.calls.find((call) => call[1] === "channels_admin")?.[2],
      ).toMatchObject({ enabled: false, settingsOnly: true }),
    );
  });

  it("hides settings once the settings read is refused during an outage", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    let demoted = false;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings") {
        if (demoted)
          throw new ChannelsRequestError(
            "channels administration permission required",
            403,
          );
        return { ...snapshot, threads: {}, messages: [], instances: {} };
      }
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const settings = screen.getByRole("button", { name: "Channels settings" });
    expect(settings.hasAttribute("disabled")).toBe(false);

    demoted = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);
    expect(screen.queryByText("You can no longer read Channels")).toBeNull();
  });

  it("hides settings when a held settings read is refused", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const settings = screen.getByRole("button", { name: "Channels settings" });

    let refuse: (failure: Error) => void = () => {};
    let settingsReads = 0;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings") {
        settingsReads++;
        if (settingsReads === 1)
          return { ...snapshot, threads: {}, messages: [], instances: {} };
        return new Promise((_, reject) => {
          refuse = reject;
        });
      }
      return respond(project, operation, args);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settings.hasAttribute("disabled")).toBe(false);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settingsReads).toBe(2);

    await act(async () => {
      refuse(
        new ChannelsRequestError(
          "channels administration permission required",
          403,
        ),
      );
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);
    expect(screen.queryByText("You can no longer read Channels")).toBeNull();
  });

  it("shows the outage instead of messages read under earlier access", async () => {
    vi.useFakeTimers();
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(inConversation().getByText(/onerror/)).toBeDefined();

    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      return respond(project, operation, args);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(screen.queryByText(/onerror/)).toBeNull();
    expect(
      screen.getByText("Messages can't be opened right now"),
    ).toBeDefined();
  });

  it("keeps reading Channels when only an administrative change is refused", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const settings = screen.getByRole("button", { name: "Channels settings" });
    fireEvent.click(settings);
    // Snapshots after the refusal never land, so only the refusal itself can
    // withdraw the administrative controls.
    let refused = false;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_admin") {
        refused = true;
        throw new ChannelsRequestError(
          "channels administration permission required",
          403,
        );
      }
      if (operation === undefined && refused) return new Promise(() => {});
      return respond(project, operation, args);
    });
    fireEvent.click(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(
      screen.queryByRole("switch", {
        name: "Channels available to this project",
      }),
    ).toBeNull();
    expect(
      screen.getByText("Only project admins can change this."),
    ).toBeDefined();
    expect(screen.queryByText("You can no longer read Channels")).toBeNull();
    expect(
      inConversation().getByText(/onerror/, { exact: false }),
    ).toBeDefined();
  });

  it("does not let a settings read begun before an edit's refusal show settings again", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    let settingsReads = 0;
    let deliver: () => void = () => {};
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings") {
        settingsReads++;
        const answer = {
          ...snapshot,
          threads: {},
          messages: [],
          instances: {},
        };
        if (settingsReads === 1) return answer;
        return new Promise((resolve) => {
          deliver = () => resolve(answer);
        });
      }
      if (operation === "channels_admin")
        throw new ChannelsRequestError(
          "channels administration permission required",
          403,
        );
      return respond(project, operation, args);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    const settings = screen.getByRole("button", { name: "Channels settings" });
    fireEvent.click(settings);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settingsReads).toBe(2);

    fireEvent.click(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);

    await act(async () => {
      deliver();
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);
  });

  it("honors an edit's refusal that lands after an outage reset the board", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const settings = screen.getByRole("button", { name: "Channels settings" });
    fireEvent.click(settings);

    let refuse: (failure: Error) => void = () => {};
    let settingsReads = 0;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings") {
        settingsReads++;
        if (settingsReads === 1)
          return { ...snapshot, threads: {}, messages: [], instances: {} };
        return new Promise(() => {});
      }
      if (operation === "channels_admin")
        return new Promise((_, reject) => {
          refuse = reject;
        });
      return respond(project, operation, args);
    });
    fireEvent.click(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    );
    // Two outage polls reset the board while the edit is held, and the
    // second settings read never answers.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settings.hasAttribute("disabled")).toBe(false);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });

    await act(async () => {
      refuse(
        new ChannelsRequestError(
          "channels administration permission required",
          403,
        ),
      );
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);
    expect(screen.queryByText("You can no longer read Channels")).toBeNull();
  });

  it.each([
    { settingsStatus: 403, next: 500, showsSettings: false },
    { settingsStatus: undefined, next: 500, showsSettings: true },
  ])(
    "keeps the outage until a snapshot succeeds (settings $settingsStatus, then snapshot $next)",
    async ({ settingsStatus, next, showsSettings }) => {
      vi.useFakeTimers();
      snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
      snapshot.grants = {};
      mount();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      let snapshotStatus = 503;
      request.mockImplementation(async (project, operation, args) => {
        if (operation === undefined)
          throw new ChannelsRequestError("unavailable", snapshotStatus);
        if (operation === "channels_settings") {
          if (settingsStatus !== undefined)
            throw new ChannelsRequestError("refused", settingsStatus);
          return { ...snapshot, threads: {}, messages: [], instances: {} };
        }
        return respond(project, operation, args);
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
      });
      snapshotStatus = next;
      await act(async () => {
        await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
      });
      expect(
        screen
          .getByRole("button", { name: "Channels settings" })
          .hasAttribute("disabled"),
      ).toBe(!showsSettings);
      expect(
        screen.getByText("Messages can't be opened right now"),
      ).toBeDefined();
      expect(screen.queryByText("You can no longer read Channels")).toBeNull();
    },
  );

  it("does not let a delayed save restore access a newer snapshot withdrew", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: true, canAdmin: true };
    snapshot.grants = {};
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    fireEvent.click(screen.getByRole("button", { name: "Channels settings" }));

    let deliver: () => void = () => {};
    let snapshots = 0;
    const saved = { ...snapshot, threads: {}, messages: [], instances: {} };
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_admin")
        return new Promise((resolve) => {
          deliver = () => resolve({ ...saved, enabled: false });
        });
      if (operation === undefined) {
        snapshots++;
        // The first poll after the save withdraws read-all and
        // administration; every later one is held.
        if (snapshots > 1) return new Promise(() => {});
        snapshot.viewer = {
          canConnect: true,
          canReadAll: false,
          canAdmin: false,
        };
      }
      return respond(project, operation, args);
    });
    fireEvent.click(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(
      screen.queryByRole("switch", {
        name: "Channels available to this project",
      }),
    ).toBeNull();

    await act(async () => {
      deliver();
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(snapshots).toBeGreaterThan(1);
    expect(
      screen.queryByRole("switch", {
        name: "Channels available to this project",
      }),
    ).toBeNull();
    expect(screen.queryByText("You can no longer read Channels")).toBeNull();
  });

  it.each([
    { edit: "remove the exception", failure: "500" },
    { edit: "remove the exception", failure: "network" },
    { edit: "turn Channels off", failure: "500" },
    { edit: "turn Channels off", failure: "network" },
  ])(
    "does not show out-of-date exceptions after a save when the board refresh fails ($edit, $failure)",
    async ({ edit, failure }) => {
      vi.useFakeTimers();
      snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
      snapshot.grants = {
        "identity-2": { canConnect: false, canReadAll: false },
      };
      mount();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      fireEvent.click(
        screen.getByRole("button", { name: "Channels settings" }),
      );
      expect(screen.getByRole("button", { name: "Remove" })).toBeDefined();

      let writes = 0;
      request.mockImplementation(async (project, operation, args) => {
        if (operation === "channels_admin") {
          writes++;
          return {
            ...snapshot,
            enabled: edit !== "turn Channels off",
            grants: edit === "turn Channels off" ? snapshot.grants : {},
            threads: {},
            messages: [],
            instances: {},
          };
        }
        if (operation === undefined) {
          if (failure === "500")
            throw new ChannelsRequestError("internal error", 500);
          throw new TypeError("network error");
        }
        return respond(project, operation, args);
      });
      if (edit === "remove the exception")
        fireEvent.click(screen.getByRole("button", { name: "Remove" }));
      else
        fireEvent.click(
          screen.getByRole("switch", {
            name: "Channels available to this project",
          }),
        );
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      expect(writes).toBe(1);
      expect(screen.queryByRole("button", { name: "Remove" })).toBeNull();
      expect(
        screen.queryByText(
          "No exceptions. Everyone follows their project role.",
        ),
      ).toBeNull();
    },
  );

  it("keeps settings refused after a sign-out when the page is opened again", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    let settingsStatus: number | undefined = 403;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings") {
        if (settingsStatus === undefined) return new Promise(() => {});
        throw new ChannelsRequestError("refused", settingsStatus);
      }
      return respond(project, operation, args);
    });
    const client = newClient();
    const view = mount(null, client);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    settingsStatus = 401;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(screen.getByText("You can no longer read Channels")).toBeDefined();

    view.rerender(page(client, null, false));
    settingsStatus = undefined;
    view.rerender(page(client, null));
    for (let step = 0; step < 3; step++) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      expect(
        screen
          .getByRole("button", { name: "Channels settings" })
          .hasAttribute("disabled"),
      ).toBe(true);
    }
  });

  it("keeps settings hidden when a read after a refusal fails for another reason", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    let answer: "ok" | "refuse" | "fail" = "ok";
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings") {
        if (answer === "refuse")
          throw new ChannelsRequestError(
            "channels administration permission required",
            403,
          );
        if (answer === "fail")
          throw new ChannelsRequestError("service unavailable", 503);
        return { ...snapshot, threads: {}, messages: [], instances: {} };
      }
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const settings = screen.getByRole("button", { name: "Channels settings" });
    expect(settings.hasAttribute("disabled")).toBe(false);

    answer = "refuse";
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);

    answer = "fail";
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);
    expect(screen.queryByText("You can no longer read Channels")).toBeNull();

    answer = "ok";
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settings.hasAttribute("disabled")).toBe(false);
  });

  it("keeps settings hidden after a refusal when the page is opened again", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    let demoted = false;
    let settingsAnswer = true;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings") {
        if (!settingsAnswer) return new Promise(() => {});
        if (demoted)
          throw new ChannelsRequestError(
            "channels administration permission required",
            403,
          );
        return { ...snapshot, threads: {}, messages: [], instances: {} };
      }
      return respond(project, operation, args);
    });
    const client = newClient();
    const view = mount(null, client);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    demoted = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(
      screen
        .getByRole("button", { name: "Channels settings" })
        .hasAttribute("disabled"),
    ).toBe(true);

    view.rerender(page(client, null, false));
    // The page comes back with the snapshot still failing. While its settings
    // read is outstanding, the settings cached before the refusal must not
    // reappear.
    settingsAnswer = false;
    view.rerender(page(client, null));
    for (let step = 0; step < 3; step++) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      expect(
        screen
          .getByRole("button", { name: "Channels settings" })
          .hasAttribute("disabled"),
      ).toBe(true);
    }
  });

  it("reads settings again when a loaded page's snapshot starts failing", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(inConversation().getByText(/onerror/)).toBeDefined();

    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings")
        return {
          ...snapshot,
          enabled: false,
          threads: {},
          messages: [],
          instances: {},
        };
      return respond(project, operation, args);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(operations()).toContain("channels_settings");

    fireEvent.click(screen.getByRole("button", { name: "Channels settings" }));
    expect(
      screen
        .getByRole("switch", { name: "Channels available to this project" })
        .getAttribute("aria-checked"),
    ).toBe("false");
  });

  it("keeps settings closed to a non-administrator when messages cannot be opened", async () => {
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "channels storage unavailable: message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings")
        throw new ChannelsRequestError(
          "channels administration permission required",
          403,
        );
      return respond(project, operation, args);
    });
    mount();
    await waitFor(() => expect(operations()).toContain("channels_settings"));
    await act(async () => {});
    expect(
      screen
        .getByRole("button", { name: "Channels settings" })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(screen.queryByText("You can no longer read Channels")).toBeNull();
  });

  it("says messages can't be opened, not that access is missing, during an outage", async () => {
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings")
        throw new ChannelsRequestError("administration required", 403);
      return respond(project, operation, args);
    });
    mount();
    expect(
      await screen.findByText("Messages can't be opened right now"),
    ).toBeDefined();
    expect(screen.queryByText("Channels isn't available to you")).toBeNull();
  });

  it("keeps the settings sheet open while a snapshot retry is in flight", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    let snapshotCalls = 0;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined) {
        snapshotCalls++;
        if (snapshotCalls > 1) return new Promise(() => {});
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      }
      if (operation === "channels_settings")
        return { ...snapshot, threads: {}, messages: [], instances: {} };
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    fireEvent.click(screen.getByRole("button", { name: "Channels settings" }));
    expect(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    ).toBeDefined();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(snapshotCalls).toBeGreaterThan(1);
    expect(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    ).toBeDefined();
  });

  it("treats a refused sign-in on the settings read as being signed out", async () => {
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings")
        throw new ChannelsRequestError("authentication required", 401);
      return respond(project, operation, args);
    });
    mount();
    expect(
      await screen.findByText("You can no longer read Channels"),
    ).toBeDefined();
    expect(
      screen
        .getByRole("button", { name: "Channels settings" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  it("does not bring settings back when a save answers after a refusal", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    let demoted = false;
    let answerSave: (value: unknown) => void = () => {};
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings") {
        if (demoted)
          throw new ChannelsRequestError("administration required", 403);
        return { ...snapshot, threads: {}, messages: [], instances: {} };
      }
      if (operation === "channels_admin")
        return new Promise((resolve) => {
          answerSave = resolve;
        });
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const settings = screen.getByRole("button", { name: "Channels settings" });
    fireEvent.click(settings);
    fireEvent.click(
      screen.getByRole("switch", {
        name: "Channels available to this project",
      }),
    );

    demoted = true;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);

    await act(async () => {
      answerSave({ ...snapshot, enabled: false, threads: {}, messages: [] });
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(settings.hasAttribute("disabled")).toBe(true);
  });

  it("withholds the cached board when settings report Channels turned off", async () => {
    vi.useFakeTimers();
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: true };
    snapshot.grants = {};
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(inConversation().getByText(/onerror/)).toBeDefined();

    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        throw new ChannelsRequestError(
          "message encryption is unavailable",
          503,
        );
      if (operation === "channels_settings")
        return {
          ...snapshot,
          enabled: false,
          threads: {},
          messages: [],
          instances: {},
        };
      return respond(project, operation, args);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS + 1);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(screen.queryByText(/onerror/)).toBeNull();
  });

  it("never opens a session for someone who is only reading", async () => {
    vi.useFakeTimers();
    snapshot.threads["thread-2"] = { id: "thread-2", title: "Implementation" };
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    openConversation(/Implementation/);
    fireEvent.click(screen.getByRole("button", { name: "Follow" }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(operations()).not.toContain("channels_dashboard_session");
    expect(operations()).not.toContain("channels_connect");
    expect(operations()).toContain("channels_follow");
  });

  it("keeps a failed message in the composer and retries it with the same key", async () => {
    mount();
    await screen.findByRole("heading", { name: /Planning/ });
    fireEvent.change(composer(), { target: { value: "Needs to survive" } });
    composer().focus();
    let posted = false;
    request.mockImplementation(async (project, operation) => {
      if (operation === "channels_post" && !posted) {
        posted = true;
        throw new Error("Channels is briefly unavailable");
      }
      return respond(project, operation);
    });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));

    expect((await screen.findByRole("alert")).textContent).toContain(
      "Channels is briefly unavailable",
    );
    expect(composer().value).toBe("Needs to survive");
    expect(document.activeElement).toBe(composer());

    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await waitFor(() => expect(composer().value).toBe(""));
    const posts = request.mock.calls.filter(
      (call) => call[1] === "channels_post",
    );
    expect(posts).toHaveLength(2);
    expect(posts[0]![2]).toEqual(posts[1]![2]);
  });

  it("keeps a draft edited after a failed send when the retry succeeds", async () => {
    mount();
    await screen.findByRole("heading", { name: /Planning/ });
    fireEvent.change(composer(), { target: { value: "First version" } });
    let posted = false;
    request.mockImplementation(async (project, operation) => {
      if (operation === "channels_post" && !posted) {
        posted = true;
        throw new Error("Channels is briefly unavailable");
      }
      return respond(project, operation);
    });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await screen.findByRole("alert");

    fireEvent.change(composer(), { target: { value: "Second version" } });
    fireEvent.click(screen.getByRole("button", { name: "Try again now" }));
    await waitFor(() =>
      expect(
        request.mock.calls.filter((call) => call[1] === "channels_post"),
      ).toHaveLength(2),
    );
    const posts = request.mock.calls.filter(
      (call) => call[1] === "channels_post",
    );
    expect(posts[0]![2]).toEqual(posts[1]![2]);
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    expect(composer().value).toBe("Second version");
  });

  it("follows long incoming messages but preserves intentional scrollback", async () => {
    vi.useFakeTimers();
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const pane = screen.getByLabelText("Thread messages");
    let height = 1000;
    Object.defineProperties(pane, {
      scrollHeight: { configurable: true, get: () => height },
      clientHeight: { configurable: true, value: 400 },
    });
    pane.scrollTop = 600;
    fireEvent.scroll(pane);
    const append = async (id: number) => {
      snapshot = {
        ...snapshot,
        cursor: id,
        messages: [
          ...snapshot.messages,
          {
            id,
            threadId: "thread-1",
            instanceId: "instance-2",
            subjectId: "identity-2",
            text: `Incoming ${id}`,
            createdAt: "2026-01-01T00:01:00Z",
          },
        ],
      };
      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000);
      });
    };
    height = 1600;
    await append(2);
    expect(pane.scrollTop).toBe(1600);
    pane.scrollTop = 200;
    fireEvent.scroll(pane);
    height = 2000;
    await append(3);
    expect(pane.scrollTop).toBe(200);
    pane.scrollTop = 1600;
    fireEvent.scroll(pane);
    height = 2400;
    await append(4);
    expect(pane.scrollTop).toBe(2400);
  });

  it("preserves composition, selection, caret and scroll while polling reconciles new messages", async () => {
    vi.useFakeTimers();
    withBrowserSession();
    snapshot.threads["thread-2"] = { id: "thread-2", title: "Implementation" };
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(
      screen.queryByRole("status", { name: "Loading conversations" }),
    ).toBeNull();

    // Hold a snapshot refresh open across the viewer's work, so a request
    // made before their selection completes after it.
    let completeRefresh!: (value: ChannelsSnapshot) => void;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === undefined)
        return new Promise<ChannelsSnapshot>((resolve) => {
          completeRefresh = resolve;
        });
      return respond(project, operation, args);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS);
    });

    // Changing the selection and composing during an in-flight poll must win
    // over the older request's completion.
    openConversation(/Implementation/);
    const field = composer();
    fireEvent.change(field, { target: { value: "Unsent draft" } });
    field.focus();
    field.setSelectionRange(3, 7);
    const messages = screen.getByLabelText("Thread messages");
    const conversations = screen.getByLabelText("Conversations");
    messages.scrollTop = 135;
    conversations.scrollTop = 72;
    // The held refresh answers with what the server had when it was asked;
    // the message that arrives afterwards reaches the page through a read.
    const asked = { ...snapshot, messages: [...snapshot.messages] };
    snapshot.messages.push({
      id: 2,
      threadId: "thread-2",
      instanceId: "instance-2",
      subjectId: "identity-2",
      text: "Arrived during composition",
      createdAt: "2026-01-01T00:01:00Z",
    });
    snapshot.cursor = 2;
    await act(async () => {
      completeRefresh(asked);
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });

    expect(
      inConversation().getByText("Arrived during composition"),
    ).toBeDefined();
    expect(
      screen.getByRole("heading", { name: /Implementation/ }),
    ).toBeDefined();
    expect(composer()).toBe(field);
    expect(field.value).toBe("Unsent draft");
    expect(document.activeElement).toBe(field);
    expect([field.selectionStart, field.selectionEnd]).toEqual([3, 7]);
    expect(screen.getByLabelText("Thread messages")).toBe(messages);
    expect(messages.scrollTop).toBe(135);
    expect(conversations.scrollTop).toBe(72);
  });

  it("keeps cached conversations and drafts mounted after a failed poll and recovery", async () => {
    vi.useFakeTimers();
    withBrowserSession();
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const field = composer();
    fireEvent.change(field, { target: { value: "Keep this draft" } });
    field.focus();
    const messages = screen.getByLabelText("Thread messages");
    messages.scrollTop = 80;
    request.mockRejectedValueOnce(new Error("Temporary refresh failure"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(screen.getByRole("alert").textContent).toContain(
      "Temporary refresh failure",
    );
    expect(composer()).toBe(field);
    expect(document.activeElement).toBe(field);
    expect(field.value).toBe("Keep this draft");
    expect(messages.scrollTop).toBe(80);
    expect(screen.getByRole("heading", { name: /Planning/ })).toBeDefined();
    expect(
      screen.queryByRole("status", { name: "Loading conversations" }),
    ).toBeNull();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });
    expect(screen.queryByRole("alert")).toBeNull();
    expect(composer()).toBe(field);
    expect(field.value).toBe("Keep this draft");
    expect(document.activeElement).toBe(field);
    expect(messages.scrollTop).toBe(80);
  });

  // Access can be withdrawn between any two requests, so whichever read
  // discovers it has to close the page down — not only the snapshot.
  it.each([
    [401, "channels_read"],
    [403, "channels_read"],
    [401, undefined],
    [403, undefined],
  ])(
    "hides cached conversations when %s arrives from %s",
    async (status, failing) => {
      vi.useFakeTimers();
      mount();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1);
      });
      expect(
        inConversation().getByText(snapshot.messages[0]!.text),
      ).toBeDefined();
      request.mockImplementation(async (project, operation, args) => {
        if (operation === failing)
          throw new ChannelsRequestError("Access revoked", status as number);
        return respond(project, operation, args);
      });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(SNAPSHOT_INTERVAL_MS);
        await vi.advanceTimersByTimeAsync(1);
      });
      const alert = screen.getByRole("alert").textContent ?? "";
      expect(alert).toContain("Access revoked");
      // Only one of these is something an administrator can restore.
      expect(alert).toContain(
        status === 401 ? "Sign in again" : "Ask a project admin",
      );
      expect(screen.queryByText(snapshot.messages[0]!.text)).toBeNull();
      expect(screen.queryByRole("textbox", { name: "Message" })).toBeNull();
      expect(
        screen.queryByRole("status", { name: "Loading conversations" }),
      ).toBeNull();
    },
  );

  it("names the people behind agents and renders message text as plain text", async () => {
    const { container } = mount();
    await screen.findAllByText("claude on laptop");
    expect(screen.getAllByText("Jordan Blake").length).toBeGreaterThan(0);
    expect(screen.queryByText(/identity-2/)).toBeNull();
    expect(
      inConversation().getByText(snapshot.messages[0]!.text),
    ).toBeDefined();
    expect(container.querySelector("img")).toBeNull();
    expect(container.querySelector('a[href^="javascript:"]')).toBeNull();
  });

  it("starts one direct conversation per agent and reuses it afterwards", async () => {
    vi.useFakeTimers();
    mount(null);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Message claude on laptop" }),
    );
    withBrowserSession();
    snapshot.threads["dm-1"] = {
      id: "dm-1",
      title: "Direct message",
      participants: ["identity-1", "identity-2"],
      instanceIds: [SESSION, "instance-2"],
    };
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(request).toHaveBeenCalledWith(target, "channels_dm", {
      instanceId: SESSION,
      recipientInstanceId: "instance-2",
    });

    fireEvent.click(
      screen.getByRole("button", { name: "Message claude on laptop" }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(
      operations().filter((operation) => operation === "channels_dm"),
    ).toHaveLength(1);
    // The reused conversation is named after the other endpoint, not an ID.
    expect(
      screen.getAllByRole("heading", { name: /claude on laptop/ }).length,
    ).toBeGreaterThan(0);
  });

  it("creates a thread everyone can read", async () => {
    mount();
    fireEvent.click(await screen.findByRole("button", { name: "New thread" }));
    fireEvent.change(
      screen.getByRole("textbox", { name: "New thread title" }),
      { target: { value: "New topic" } },
    );
    fireEvent.click(screen.getByRole("button", { name: "Create thread" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(target, "channels_create_thread", {
        instanceId: SESSION,
        title: "New topic",
      }),
    );
  });

  it("lets an administrator turn Channels on where its state is shown", async () => {
    snapshot.enabled = false;
    snapshot.grants = {};
    snapshot.viewer.canAdmin = true;
    mount();
    await screen.findByRole("heading", {
      name: "Bring people and agents into one conversation",
    });
    expect(screen.getByText("Preview").closest("header")).not.toBeNull();
    expect(
      screen.getByText(/Where your agents talk to each other/),
    ).toBeDefined();
    fireEvent.click(screen.getByRole("button", { name: "Turn on Channels" }));
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(target, "channels_admin", {
        enabled: true,
        settingsOnly: true,
      }),
    );
    expect(screen.queryByRole("textbox", { name: "Message" })).toBeNull();
  });

  it("reports an authentication failure instead of inventing an identity", async () => {
    request.mockRejectedValue(new Error("authentication required"));
    mount();
    expect((await screen.findByRole("alert")).textContent).toContain(
      "authentication required",
    );
    expect(screen.queryByRole("textbox", { name: "Message" })).toBeNull();
    expect(operations()).not.toContain("channels_dashboard_session");
  });
  it("reads forward from the last message it has, not the whole archive", async () => {
    vi.useFakeTimers();
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS + 1);
    });
    // The first read starts where the snapshot's tail ended.
    expect(readCursors()).toEqual([1]);

    snapshot.messages.push({
      id: 2,
      threadId: "thread-1",
      instanceId: "instance-2",
      subjectId: "identity-2",
      text: "Said after the snapshot",
      createdAt: "2026-01-01T00:02:00Z",
    });
    snapshot.cursor = 2;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });
    expect(inConversation().getByText("Said after the snapshot")).toBeDefined();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });
    // Each read asks only for what it has not seen, so nothing is re-sent.
    expect(readCursors()).toEqual([1, 1, 2]);
  });

  it("catches up at once when a read reports more already waiting", async () => {
    vi.useFakeTimers();
    let served = 0;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_read") {
        served++;
        if (served === 1)
          return {
            messages: [
              {
                id: 2,
                threadId: "thread-1",
                instanceId: "instance-2",
                subjectId: "identity-2",
                text: "First of a backlog",
                createdAt: "2026-01-01T00:02:00Z",
              },
            ],
            cursor: 2,
            hasMore: true,
          };
        return {
          messages:
            served === 2
              ? [
                  {
                    id: 3,
                    threadId: "thread-1",
                    instanceId: "instance-2",
                    subjectId: "identity-2",
                    text: "Rest of the backlog",
                    createdAt: "2026-01-01T00:03:00Z",
                  },
                ]
              : [],
          cursor: served === 2 ? 3 : 3,
          hasMore: false,
        };
      }
      return respond(project, operation, args);
    });
    mount();
    // One interval, plus the immediate follow-up the first read asked for.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS + 1);
    });
    expect(served).toBe(2);
    expect(inConversation().getByText("First of a backlog")).toBeDefined();
    expect(inConversation().getByText("Rest of the backlog")).toBeDefined();
  });

  it("does not trade requests with a server whose snapshot and read disagree", async () => {
    vi.useFakeTimers();
    // A snapshot that hands out a cursor its own read then rejects as stale.
    // Each call makes progress on its own, so only bounding the reaction to a
    // floor already seen stops the two endpoints chasing each other.
    const FLOOR = 900;
    snapshot.messages = [];
    snapshot.cursor = 0;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_read")
        return { messages: [], cursor: FLOOR, hasMore: true, stale: true };
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS * 12);
    });

    const snapshots = request.mock.calls.filter(
      (call) => call[1] === undefined,
    );
    const reads = request.mock.calls.filter(
      (call) => call[1] === "channels_read",
    );
    // Reads stay on their interval rather than spinning, and the stale floor
    // is only worth one extra snapshot however long this goes on.
    expect(reads.length).toBeLessThanOrEqual(13);
    expect(snapshots.length).toBeLessThanOrEqual(8);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("loads older messages a page at a time without moving the reader's view", async () => {
    vi.useFakeTimers();
    withLongHistory(120);
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });

    // Opening a conversation reads that conversation's own newest page.
    expect(historyCalls()).toEqual([{ threadId: "thread-1", limit: 50 }]);
    expect(inConversation().getByText("Earlier 72")).toBeDefined();
    expect(inConversation().queryByText("Earlier 71")).toBeNull();

    const pane = screen.getByLabelText("Thread messages");
    const height = { value: 2000 };
    measure(pane, height, 400);
    pane.scrollTop = 300;
    fireEvent.scroll(pane);

    fireEvent.click(
      screen.getByRole("button", { name: /Load older messages/ }),
    );
    height.value = 3000;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });

    // The page above arrived, and the reader is still looking at what they
    // were looking at: the same distance from the end of the conversation.
    expect(historyCalls()[1]).toEqual({
      threadId: "thread-1",
      limit: 50,
      before: 72,
    });
    expect(inConversation().getByText("Earlier 71")).toBeDefined();
    expect(pane.scrollTop).toBe(1300);
  });

  it("reads the conversations an organization has beyond the first page", async () => {
    vi.useFakeTimers();
    snapshot.threadsHasMore = true;
    snapshot.threadsNextAfter = "page-2";
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_conversations")
        return {
          threads:
            args?.after === "page-2"
              ? { "thread-older": { id: "thread-older", title: "Older topic" } }
              : {
                  "thread-oldest": {
                    id: "thread-oldest",
                    title: "Oldest topic",
                  },
                },
          hasMore: args?.after === "page-2",
          ...(args?.after === "page-2" ? { nextAfter: "page-3" } : {}),
        };
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    // Nothing is read until the reader asks: a long list must not fan out.
    expect(operations()).not.toContain("channels_conversations");

    fireEvent.click(
      screen.getByRole("button", { name: /Load more conversations/ }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(request).toHaveBeenCalledWith(target, "channels_conversations", {
      after: "page-2",
      limit: 100,
    });
    // One press is one read, however many times React renders it.
    expect(
      operations().filter(
        (operation) => operation === "channels_conversations",
      ),
    ).toHaveLength(1);
    expect(inList().getByText("Older topic")).toBeDefined();
    // The conversations already listed are still listed.
    expect(inList().getByText("Planning")).toBeDefined();

    // Each page says where the next one starts, and the offer stops when the
    // organization has no more to give.
    fireEvent.click(
      screen.getByRole("button", { name: /Load more conversations/ }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(request).toHaveBeenCalledWith(target, "channels_conversations", {
      after: "page-3",
      limit: 100,
    });
    expect(inList().getByText("Oldest topic")).toBeDefined();
    expect(
      screen.queryByRole("button", { name: /Load more conversations/ }),
    ).toBeNull();
  });

  it("offers to read the rest of the conversations again after a failure", async () => {
    vi.useFakeTimers();
    snapshot.threadsHasMore = true;
    snapshot.threadsNextAfter = "page-2";
    let failed = false;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_conversations") {
        if (!failed) {
          failed = true;
          throw new ChannelsRequestError("conversations unavailable", 503);
        }
        return {
          threads: {
            "thread-older": { id: "thread-older", title: "Older topic" },
          },
          hasMore: false,
        };
      }
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    fireEvent.click(
      screen.getByRole("button", { name: /Load more conversations/ }),
    );
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(inList().getByText(/conversations unavailable/)).toBeDefined();
    // The failure belongs to the list, not to the page: nothing else moved.
    expect(screen.getByRole("heading", { name: /Planning/ })).toBeDefined();

    fireEvent.click(inList().getByRole("button", { name: /Try again/ }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(inList().getByText("Older topic")).toBeDefined();
    expect(inList().queryByText(/conversations unavailable/)).toBeNull();
  });

  it("says nothing about more conversations when the list is complete", async () => {
    vi.useFakeTimers();
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS * 3);
    });
    expect(
      screen.queryByRole("button", { name: /Load more conversations/ }),
    ).toBeNull();
    expect(operations()).not.toContain("channels_conversations");
  });

  it("reads a conversation's newest page once while that read is in flight", async () => {
    vi.useFakeTimers();
    withLongHistory(120);
    // Hold the opening read open, so the pane renders knowing only that it
    // has not been told whether older messages exist.
    let deliver!: (page: unknown) => void;
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_history")
        return new Promise((resolve) => {
          deliver = resolve;
        });
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(historyCalls()).toHaveLength(1);

    // An empty list is already scrolled to its top. That must not count as the
    // reader asking for the page above, or it races the opening read.
    fireEvent.scroll(screen.getByLabelText("Thread messages"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(historyCalls()).toHaveLength(1);

    await act(async () => {
      deliver({
        messages: all().slice(-50),
        cursor: 121,
        hasMore: true,
        nextBefore: 72,
      });
      await vi.advanceTimersByTimeAsync(1);
    });
    // Once there is a known page above, reading upwards asks for it.
    fireEvent.scroll(screen.getByLabelText("Thread messages"));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(historyCalls()).toHaveLength(2);
    expect(historyCalls()[1]).toMatchObject({ before: 72 });
  });

  it("asks for history only for the conversation that is open", async () => {
    vi.useFakeTimers();
    withLongHistory(60);
    snapshot.threads["thread-2"] = { id: "thread-2", title: "Implementation" };
    snapshot.threads["thread-3"] = { id: "thread-3", title: "Retro" };
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS * 3);
    });
    expect(historyCalls()).toEqual([{ threadId: "thread-1", limit: 50 }]);

    openConversation(/Implementation/);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(historyCalls()).toHaveLength(2);
    expect(historyCalls()[1]).toMatchObject({ threadId: "thread-2" });
  });

  it("stays quiet when opening a conversation cannot reconcile its history", async () => {
    vi.useFakeTimers();
    withLongHistory(60);
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_history")
        throw new ChannelsRequestError("history unavailable", 500);
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    // The tail is on screen, so a background reconciliation failure is not
    // the viewer's problem — but the offer to read further stays.
    expect(inConversation().getByText("Newest in the tail")).toBeDefined();
    expect(screen.queryByText(/could not be loaded/)).toBeNull();
    const button = screen.getByRole("button", {
      name: /Load older messages/,
    });

    // Asking for it is different: a failure the viewer caused is reported.
    fireEvent.click(button);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(inConversation().getByText(/history unavailable/)).toBeDefined();
    expect(screen.getByRole("button", { name: /Try again/ })).toBeDefined();
  });

  it("stops offering older messages once retention has removed them", async () => {
    vi.useFakeTimers();
    withLongHistory(60);
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_history")
        return {
          messages: snapshot.messages,
          cursor: snapshot.cursor,
          hasMore: false,
          stale: true,
        };
      return respond(project, operation, args);
    });
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(inConversation().getByText(/no longer kept/)).toBeDefined();
    expect(
      screen.queryByRole("button", { name: /Load older messages/ }),
    ).toBeNull();
  });

  it("offers a way back to the latest message, and counts what arrived while reading back", async () => {
    vi.useFakeTimers();
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const pane = screen.getByLabelText("Thread messages");
    const height = { value: 1000 };
    measure(pane, height, 400);
    expect(screen.queryByRole("button", { name: /Jump to latest/ })).toBeNull();

    pane.scrollTop = 200;
    fireEvent.scroll(pane);
    expect(
      screen.getByRole("button", { name: /Jump to latest/ }),
    ).toBeDefined();

    snapshot.messages.push({
      id: 2,
      threadId: "thread-1",
      instanceId: "instance-2",
      subjectId: "identity-2",
      text: "Arrived while reading back",
      createdAt: "2026-01-01T00:02:00Z",
    });
    snapshot.cursor = 2;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });
    // The reader stayed where they were, and is told what they have not seen.
    expect(pane.scrollTop).toBe(200);
    const jump = screen.getByRole("button", { name: /1 new message/ });

    fireEvent.click(jump);
    expect(pane.scrollTop).toBe(1000);
    expect(screen.queryByRole("button", { name: /new message/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /Jump to latest/ })).toBeNull();
  });

  it("returns a reader to the end of the conversation when they send", async () => {
    vi.useFakeTimers();
    withBrowserSession();
    mount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    const pane = screen.getByLabelText("Thread messages");
    const height = { value: 1000 };
    measure(pane, height, 400);
    pane.scrollTop = 200;
    fireEvent.scroll(pane);
    expect(
      screen.getByRole("button", { name: /Jump to latest/ }),
    ).toBeDefined();

    fireEvent.change(composer(), { target: { value: "Back to the end" } });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    snapshot.messages.push({
      id: 2,
      threadId: "thread-1",
      instanceId: SESSION,
      subjectId: "identity-1",
      text: "Back to the end",
      createdAt: "2026-01-01T00:02:00Z",
    });
    snapshot.cursor = 2;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(POLL_INTERVAL_MS);
    });
    // Their own message is not something they have to be told about.
    expect(screen.queryByRole("button", { name: /Jump to latest/ })).toBeNull();
    expect(screen.queryByRole("button", { name: /new message/ })).toBeNull();
    expect(pane.scrollTop).toBe(1000);
  });

  it("tells a person on Home what their agent has to do to hear about a conversation", async () => {
    mount(null);
    fireEvent.click(
      await screen.findByRole("button", {
        name: "How an agent hears about new messages",
      }),
    );
    expect(screen.getByText(/channels:\/\/messages/)).toBeDefined();
    expect(screen.getByText(/channels_follow/)).toBeDefined();
    expect(
      screen.getByText(
        /subscribing without following delivers nothing from threads/,
      ),
    ).toBeDefined();
  });

  it("reports a send the organization throttled as worth retrying", async () => {
    mount();
    await screen.findByRole("heading", { name: /Planning/ });
    fireEvent.change(composer(), { target: { value: "One too many" } });
    request.mockImplementation(async (project, operation, args) => {
      if (operation === "channels_post")
        throw new ChannelsRequestError("write burst limit reached", 429);
      return respond(project, operation, args);
    });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Too many messages at once");
    expect(alert.textContent).toContain("will not be duplicated");
    // Throttling is not revocation: the conversation stays readable.
    expect(composer().value).toBe("One too many");
    expect(screen.getByRole("heading", { name: /Planning/ })).toBeDefined();
  });

  it("refuses to send a message the server would reject as too long", async () => {
    mount();
    await screen.findByRole("heading", { name: /Planning/ });
    // Each of these characters is three bytes, so the byte limit is reached
    // well before the character count suggests.
    fireEvent.change(composer(), { target: { value: "あ".repeat(11_000) } });
    expect(screen.getByRole("button", { name: "Send message" })).toHaveProperty(
      "disabled",
      true,
    );
    expect(screen.getByText(/Too long to send/)).toBeDefined();
  });
});

describe("selected project", () => {
  it("admits an explicit project exception without native Channels scopes", async () => {
    access.allowed = false;
    snapshot.grants = { "identity-1": { canConnect: true, canReadAll: false } };
    snapshot.viewer = { canConnect: true, canReadAll: false, canAdmin: false };
    mount();
    await waitFor(() => expect(composer()).toBeTruthy());
    fireEvent.change(composer(), {
      target: { value: "Explicit project access" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send message" }));
    await waitFor(() => expect(operations()).toContain("channels_post"));
    expect(request).toHaveBeenCalledWith(
      target,
      "channels_dashboard_session",
      expect.any(Object),
    );
  });

  it("withholds conversations for an explicit project denial", async () => {
    access.allowed = false;
    snapshot.grants = {
      "identity-1": { canConnect: false, canReadAll: false },
    };
    snapshot.viewer = { canConnect: false, canReadAll: false, canAdmin: false };
    snapshot.threads = {};
    snapshot.messages = [];
    snapshot.instances = {};
    mount();
    await screen.findByRole("heading", {
      name: "You can't take part in Channels",
    });
    expect(screen.queryByRole("textbox", { name: "Message" })).toBeNull();
    expect(screen.queryByText("Planning")).toBeNull();
    expect(operations()).not.toContain("channels_dashboard_session");
    expect(operations()).not.toContain("channels_read");
  });

  it("shows no protected content when the project denies effective access", async () => {
    access.allowed = false;
    request.mockRejectedValue(new ChannelsRequestError("Forbidden", 403));
    mount();
    await screen.findByRole("heading", {
      name: "You can no longer read Channels",
    });
    expect(screen.queryByRole("textbox", { name: "Message" })).toBeNull();
    expect(screen.queryByText("Planning")).toBeNull();
    expect(operations()).not.toContain("channels_dashboard_session");
    expect(operations()).not.toContain("channels_read");
  });

  it.each(["project", "organization"] as const)(
    "forgets drafts and private content immediately on a %s switch",
    async (boundary) => {
      const client = new QueryClient({
        defaultOptions: {
          queries: { retry: false },
          mutations: { retry: false },
        },
      });
      const tree = () => (
        <QueryClientProvider client={client}>
          <TooltipProvider>
            <MemoryRouter
              initialEntries={["/org/project/channels?thread=thread-1"]}
            >
              <Channels />
            </MemoryRouter>
          </TooltipProvider>
        </QueryClientProvider>
      );
      const view = render(tree());
      await waitFor(() => expect(composer()).toBeTruthy());
      fireEvent.change(composer(), {
        target: { value: "Private unsent draft" },
      });
      expect(composer().value).toBe("Private unsent draft");
      let resolve!: (snapshot: ChannelsSnapshot) => void;
      const pending = new Promise<ChannelsSnapshot>((done) => {
        resolve = done;
      });
      request.mockImplementation(async (_target, operation) =>
        operation ? respond(_target, operation) : pending,
      );
      if (boundary === "organization") {
        selected.orgId = "other-org";
        selected.orgSlug = "other-org";
      } else {
        selected.projectId = "project-2";
        selected.projectSlug = "other-project";
      }
      view.rerender(tree());
      expect(screen.queryByText("Planning")).toBeNull();
      expect(screen.queryByDisplayValue("Private unsent draft")).toBeNull();
      await act(async () => resolve(snapshot));
      await waitFor(() => expect(composer()).toBeTruthy());
      expect(composer().value).toBe("");
      fireEvent.click(screen.getByRole("button", { name: /^Home/ }));
      expect(
        await screen.findByText((text) =>
          text.endsWith(
            `/channels/${selected.orgSlug}/${selected.projectSlug}/mcp`,
          ),
        ),
      ).toBeDefined();
      expect(request).toHaveBeenCalledWith(
        {
          organizationSlug: selected.orgSlug,
          projectSlug: selected.projectSlug,
        },
        undefined,
        undefined,
        expect.any(AbortSignal),
      );
    },
  );
});
