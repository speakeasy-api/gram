import type { AuditLog } from "@gram/client/models/components/auditlog.js";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantsAuditLog } from "./AssistantAuditLog";

const state = vi.hoisted(() => ({
  logs: [] as AuditLog[],
}));

vi.mock("nuqs", () => ({
  useQueryState: () => ["all", vi.fn()],
}));

vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "acme", projectSlug: "prod" }),
}));

vi.mock("@/routes", () => ({
  useRoutes: () => ({
    agentSessions: {
      href: () => "/acme/projects/prod/agent-sessions",
    },
  }),
}));

vi.mock("@/components/page-eyebrow", () => ({
  PageEyebrow: () => null,
}));

vi.mock("@/components/identity-link", () => ({
  IdentityLink: ({ children }: { children: React.ReactNode }) => (
    <span>{children}</span>
  ),
}));

vi.mock("@gram/client/react-query/assistantsList.js", () => ({
  useAssistantsList: () => ({
    data: { assistants: [{ id: "asst-1", name: "Ops Assistant" }] },
  }),
}));

vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({
    data: { members: [{ id: "user-1", name: "Ada Lovelace" }] },
  }),
}));

vi.mock("@gram/client/react-query/auditLogs.js", () => ({
  useAuditLogsInfinite: () => ({
    data: {
      pages: [{ result: { logs: state.logs } }],
    },
    error: null,
    fetchNextPage: vi.fn(),
    hasNextPage: false,
    isFetching: false,
    isFetchingNextPage: false,
    isLoading: false,
  }),
}));

function makeLog(overrides: Partial<AuditLog> = {}): AuditLog {
  return {
    id: "log-1",
    action: "assistant:tool_call",
    actingSurface: "unknown",
    actorId: "agent-1",
    actorType: "agent",
    subjectId: "asst-1",
    subjectType: "assistant",
    subjectDisplayName: "run_query",
    subjectSlug: "analytics",
    createdAt: new Date("2026-06-01T12:00:00Z"),
    metadata: {
      tool_name: "run_query",
      toolset_slug: "analytics",
      chat_id: "chat-123",
      authorizer_urn: "user:user-1",
      params: { sql: "select 1" },
      params_truncated: true,
    },
    ...overrides,
  };
}

beforeEach(() => {
  state.logs = [];
});

afterEach(() => {
  cleanup();
});

describe("AssistantsAuditLog", () => {
  it("links tool calls to the conversation and never displays tool-call parameters", () => {
    state.logs = [makeLog()];

    render(
      <MemoryRouter>
        <AssistantsAuditLog />
      </MemoryRouter>,
    );

    expect(screen.getByText("Ops Assistant")).toBeTruthy();
    expect(screen.getByText("Ada Lovelace")).toBeTruthy();
    expect(screen.getByText("run_query")).toBeTruthy();
    expect(screen.getByText("analytics")).toBeTruthy();

    const link = screen.getByRole("link", { name: "View conversation" });
    expect(link.getAttribute("href")).toBe(
      "/acme/projects/prod/agent-sessions?chatId=chat-123",
    );

    expect(screen.queryByRole("button", { name: /params/i })).toBeNull();
    expect(screen.queryByText(/select 1/i)).toBeNull();
  });

  it("omits the conversation link when chat_id is absent", () => {
    state.logs = [
      makeLog({
        id: "log-2",
        metadata: {
          tool_name: "run_query",
          toolset_slug: "analytics",
          thread_id: "thread-only",
        },
      }),
    ];

    render(
      <MemoryRouter>
        <AssistantsAuditLog />
      </MemoryRouter>,
    );

    expect(screen.getByText("run_query")).toBeTruthy();
    expect(
      screen.queryByRole("link", { name: "View conversation" }),
    ).toBeNull();
  });

  it("suppresses the conversation link when chat_id matches thread_id", () => {
    state.logs = [
      makeLog({
        id: "log-3",
        metadata: {
          tool_name: "run_query",
          toolset_slug: "analytics",
          thread_id: "thread-1",
          chat_id: "thread-1",
        },
      }),
    ];

    render(
      <MemoryRouter>
        <AssistantsAuditLog />
      </MemoryRouter>,
    );

    expect(screen.getByText("run_query")).toBeTruthy();
    expect(
      screen.queryByRole("link", { name: "View conversation" }),
    ).toBeNull();
  });
});
