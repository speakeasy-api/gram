import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  cleanup,
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ProjectSuspectedProblem } from "@gram/client/models/components/projectsuspectedproblem.js";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { resetConnectionHealthLatch } from "@/pages/mcp-sessions/connection-health/flag";
import { formatSince } from "@/pages/mcp-sessions/connection-health/format";

const state = vi.hoisted(() => ({
  flag: "enabled" as "enabled" | "disabled" | "loading",
  scopes: ["log:read"] as string[],
  rbacLoading: false,
  // Every member who opens the project can view it.
  projectRead: true,
  // A support or impersonated session.
  restricted: false,
  logsEnabled: true,
  logsPending: false,
  logsError: false,
  projectId: "project-1",
  projectSlug: "project",
  // The project the viewer's log:read grant is on.
  logReadProject: "project-1",
  hold: null as null | { release: () => void },
  connections: {
    ok: true,
    loggingEnabled: true,
    viewerScope: "all",
    peopleHidden: undefined as boolean | undefined,
    problems: [] as ProjectSuspectedProblem[],
    total: undefined as number | undefined,
    status: 503,
    // Listed only to a read of more than the card's five rows.
    more: [] as ProjectSuspectedProblem[],
    // The viewer scope a read of more than five rows answers with.
    moreViewerScope: "all",
  },
  connectionCalls: [] as unknown[],
  // The detail endpoint's answer: ok, or the status it refuses with.
  detailStatus: 200,
  detailCalls: 0,
  detailRequests: [] as {
    userSessionIssuerId: string;
    serverId?: string;
    id: string;
  }[],
  detailHold: null as null | { release: () => void },
  prompts: [] as { prompt: string; options?: unknown }[],
  dockOpened: 0,
  failingTools: [] as Record<string, unknown>[],
  weekFails: false,
  signals: [] as Record<string, unknown>[],
  signalsFail: false,
}));

const unavailable = (status = 503) =>
  new GramError("unavailable", {
    response: new Response("", { status }),
    request: new Request("http://localhost/rpc"),
    body: "",
  });

vi.mock(
  "@gram/client/funcs/mcpConnectionHealthListProjectSuspectedProblems.js",
  () => ({
    mcpConnectionHealthListProjectSuspectedProblems: (
      _client: unknown,
      request: unknown,
    ) => {
      state.connectionCalls.push(request);
      const c = state.connections;
      const limit = (
        request as {
          listProjectSuspectedProblemsRequestBody: { limit: number };
        }
      ).listProjectSuspectedProblemsRequestBody.limit;
      const answer = () =>
        c.ok
          ? {
              ok: true,
              value: {
                loggingEnabled: c.loggingEnabled,
                connectionViewerScope:
                  limit > 5 ? c.moreViewerScope : c.viewerScope,
                peopleHidden: c.peopleHidden,
                problems: limit > 5 ? [...c.problems, ...c.more] : c.problems,
                problemsTotal: c.total ?? c.problems.length,
              },
            }
          : { ok: false, error: unavailable(c.status) };
      if (!state.hold) return Promise.resolve(answer());
      return new Promise((resolve) => {
        state.hold = { release: () => resolve(answer()) };
      });
    },
  }),
);
vi.mock("@gram/client/funcs/mcpConnectionHealthGetSuspectedProblem.js", () => ({
  mcpConnectionHealthGetSuspectedProblem: (
    _client: unknown,
    request: {
      getSuspectedProblemRequestBody: {
        userSessionIssuerId: string;
        serverId?: string;
        id: string;
      };
    },
  ) => {
    state.detailCalls += 1;
    state.detailRequests.push(request.getSuspectedProblemRequestBody);
    const answer = () =>
      state.detailStatus === 200
        ? {
            ok: true,
            value: {
              loggingEnabled: true,
              connectionViewerScope: "all",
              found: false,
            },
          }
        : { ok: false, error: unavailable(state.detailStatus) };
    if (!state.detailHold) return Promise.resolve(answer());
    return new Promise((resolve) => {
      state.detailHold = { release: () => resolve(answer()) };
    });
  },
}));
vi.mock("@gram/client/funcs/telemetryGetObservabilityOverview", () => ({
  telemetryGetObservabilityOverview: () =>
    Promise.resolve(
      state.weekFails
        ? { ok: false, error: unavailable() }
        : {
            ok: true,
            value: {
              topToolsByFailureRate: state.failingTools,
              timeSeries: [],
              summary: { totalCost: 0 },
              comparison: { totalCost: 0 },
            },
          },
    ),
}));
vi.mock("@gram/client/funcs/telemetryGetToolUsageUsers", () => ({
  telemetryGetToolUsageUsers: () =>
    Promise.resolve({ ok: true, value: { users: [] } }),
}));
vi.mock("@gram/client/react-query/_context.js", () => ({
  useGramContext: () => ({}),
}));
vi.mock("@gram/client/react-query/productFeatures.js", () => ({
  useProductFeatures: () => ({
    data:
      state.logsPending || state.logsError
        ? undefined
        : { logsEnabled: state.logsEnabled },
    isPending: state.logsPending,
    isError: state.logsError,
  }),
}));
vi.mock("@gram/client/react-query/riskSignals.js", () => ({
  useRiskSignals: (_req: unknown, _sec: unknown, opts: { enabled: boolean }) =>
    opts.enabled
      ? {
          data: state.signalsFail ? undefined : { signals: state.signals },
          isPending: false,
          isError: state.signalsFail,
        }
      : { data: undefined, isPending: true, isError: false },
}));
vi.mock("@gram/client/react-query/accessRequests.js", () => ({
  useAccessRequests: () => ({
    data: undefined,
    isPending: true,
    isError: false,
  }),
}));
vi.mock("@/components/project/projectOverviewQuery", () => ({
  buildProjectOverviewQuery: (_client: unknown, args: unknown) => ({
    queryKey: ["overview", args],
    queryFn: () => Promise.resolve({ summary: { topServers: [] } }),
  }),
}));
vi.mock("@/hooks/useFeatureFlag", () => ({
  useFeatureFlag: (name: string) => ({
    status: name === "mcp-connection-health" ? state.flag : "disabled",
  }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({
    // Project scopes count only for the project asked about.
    hasScope: (scope: string, resourceId?: string) =>
      !state.rbacLoading &&
      (scope === "project:read"
        ? state.projectRead && resourceId === state.projectId
        : state.scopes.includes(scope) &&
          (scope === "org:admin" || resourceId === state.logReadProject)),
    isLoading: state.rbacLoading,
  }),
}));
vi.mock("@/contexts/Auth", () => ({
  useOrganization: () => ({ id: "org-1" }),
  useSession: () => ({ user: { id: "user-1" }, organization: { id: "org-1" } }),
  useProject: () => ({ id: state.projectId, slug: state.projectSlug }),
  useIsPlatformAdmin: () => false,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => ({ orgSlug: "org", projectSlug: "project" }),
}));
vi.mock("@/components/insights-context", () => ({
  useInsightsState: () => ({
    sendPrompt: (prompt: string, options?: unknown) =>
      state.prompts.push({ prompt, options }),
    setIsExpanded: () => (state.dockOpened += 1),
  }),
}));
// The panel itself is tested with its pages; here it shows what it was given.
vi.mock(
  "@/pages/mcp-sessions/connection-health/ProblemDetailSheet",
  async () => {
    const { useAskAiTarget } =
      await import("@/pages/mcp-sessions/connection-health/askTarget");
    const { investigationPrompt } =
      await import("@/pages/mcp-sessions/connection-health/investigation");
    const { useSuspectedProblem } =
      await import("@/pages/mcp-sessions/connection-health/api");
    return {
      ProblemDetailSheet: ({
        id,
        providerId,
        serverId,
        onClose,
        locating,
      }: {
        id: string | null;
        providerId: string;
        serverId?: string;
        onClose: () => void;
        locating?: boolean;
      }) => {
        const ask = useAskAiTarget();
        // Reads the detail as the real sheet does, so a test can see a cached payload.
        const detail = useSuspectedProblem({ providerId, serverId }, id);
        if (!id) return null;
        return (
          <div
            role="dialog"
            aria-label={`Problem ${id}`}
            data-provider={providerId}
            data-server={serverId ?? ""}
            data-detail={detail.data && !locating ? "shown" : "none"}
            data-locating={locating ? "yes" : "no"}
          >
            <button type="button" onClick={onClose}>
              Close
            </button>
            <button
              type="button"
              onClick={() => {
                onClose();
                ask?.(
                  investigationPrompt({
                    question: "Why are they failing?",
                    context: "People: <b>Ann</b>",
                  }),
                );
              }}
            >
              Ask AI to investigate
            </button>
          </div>
        );
      },
    };
  },
);
vi.mock("@/hooks/useReadableAgents", () => ({
  useReadableAgents: () => ({ data: [], isError: false }),
}));
vi.mock("@/components/tool-usage-identity", () => ({
  ToolUsageIdentity: () => null,
}));
vi.mock("@/components/chart/stat-tile", () => ({ StatTile: () => null }));
vi.mock("@/pages/security/use-risk-content-restricted", () => ({
  useRiskContentRestricted: () => state.restricted,
}));
vi.mock("@/pages/costs/Sparkline", () => ({ Sparkline: () => null }));
vi.mock("@/components/ui/Skeleton", () => ({
  Skeleton: () => <div data-testid="skeleton" />,
}));
vi.mock("@/components/ui/Card", () => ({
  Card: {
    Dashboard: ({
      title,
      tooltip,
      action,
      children,
    }: {
      title: string;
      tooltip?: string;
      action?: ReactNode;
      children: ReactNode;
    }) => (
      <section aria-label={title} data-tooltip={tooltip}>
        <header>{action}</header>
        {children}
      </section>
    ),
  },
}));

import { HomeWidgets } from "./HomeWidgets";
import { useConnectionProblems } from "./useConnectionProblems";

const NOW = new Date(2026, 10, 20, 12, 0);
const today = (h: number, m: number) => new Date(2026, 10, 20, h, m);

// The SDK's parsed shape: it turns the API's ISO strings into Dates.
function problem(
  id: string,
  extra: Partial<ProjectSuspectedProblem> = {},
): ProjectSuspectedProblem {
  return {
    id,
    headline: `Problem ${id}`,
    fact: `Fact ${id}`,
    since: today(9, 5),
    lastFailedAt: today(11, 0),
    suspectedProblemPart: "service",
    suspectedProblemRule: "same_server",
    peopleCount: 2,
    scope: { kind: "server", id: "srv-1", name: "Wiki" },
    filters: { from: today(9, 0) },
    ...extra,
  };
}

/** Shows the address and goes back, as the browser would. */
function Address(): JSX.Element {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output aria-label="Address">{`${location.pathname}${location.search}`}</output>
      <button type="button" onClick={() => void navigate(-1)}>
        Back
      </button>
    </>
  );
}

function renderWidgets(
  at: string | string[] = "/org/projects/project",
  client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  }),
): {
  rerender: () => void;
  client: QueryClient;
} {
  const tree = () => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={typeof at === "string" ? [at] : at}>
        <HomeWidgets />
        <Address />
      </MemoryRouter>
    </QueryClientProvider>
  );
  const view = render(tree());
  return { rerender: () => view.rerender(tree()), client };
}

const failingTool = {
  gramUrn: "tools:http:x:search",
  failureCount: 3,
  failureRate: 0.5,
  callCount: 6,
};
const criticalSignal = {
  ruleId: "rule-1",
  description: "Agent reads secrets",
  findings: 4,
  severity: "critical",
};

const card = () => screen.getByRole("region", { name: "Needs attention" });
// Connection rows open a page; the card's own rows ask the terminal.
const rows = () => within(card()).queryAllByRole("link");
const items = () =>
  within(card())
    .queryAllByRole("listitem")
    .map((li) => li.textContent ?? "");
const PARTIAL =
  "Couldn't check for MCP connection problems, so some may be missing.";
const EMPTY = "Nothing needs attention this week.";
const PEOPLE_HIDDEN = "People are not shown here.";
const LOAD_ERROR = "Couldn't load this data. Try reloading the page.";

async function settled(): Promise<void> {
  await waitFor(() =>
    expect(within(card()).queryAllByTestId("skeleton")).toHaveLength(0),
  );
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"], now: NOW });
  resetConnectionHealthLatch();
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  state.flag = "enabled";
  state.scopes = ["log:read"];
  state.rbacLoading = false;
  state.projectRead = true;
  state.restricted = false;
  state.logsEnabled = true;
  state.logsPending = false;
  state.logsError = false;
  state.projectId = "project-1";
  state.projectSlug = "project";
  state.logReadProject = "project-1";
  state.hold = null;
  state.connections = {
    ok: true,
    loggingEnabled: true,
    viewerScope: "all",
    peopleHidden: undefined,
    problems: [],
    total: undefined,
    status: 503,
    more: [],
    moreViewerScope: "all",
  };
  state.connectionCalls = [];
  state.detailStatus = 200;
  state.detailCalls = 0;
  state.detailRequests = [];
  state.detailHold = null;
  state.prompts = [];
  state.dockOpened = 0;
  state.failingTools = [];
  state.weekFails = false;
  state.signals = [];
  state.signalsFail = false;
});

describe("Needs attention connection rows", () => {
  it("waits on the flag and does not read problems while it loads", async () => {
    state.flag = "loading";
    state.connections.problems = [problem("a")];
    renderWidgets();
    await act(async () => {});
    expect(within(card()).getAllByTestId("skeleton").length).toBeGreaterThan(0);
    expect(state.connectionCalls).toHaveLength(0);
  });

  it("waits on the viewer's permissions and does not read problems while they load", async () => {
    state.rbacLoading = true;
    state.connections.problems = [problem("a")];
    renderWidgets();
    await act(async () => {});
    expect(within(card()).getAllByTestId("skeleton").length).toBeGreaterThan(0);
    expect(state.connectionCalls).toHaveLength(0);
  });

  it("reads nothing and shows no rows with the flag off", async () => {
    state.flag = "disabled";
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
    expect(within(card()).getByText(EMPTY)).toBeTruthy();
  });

  it("reads nothing and shows no rows without connection activity access", async () => {
    state.scopes = [];
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
    expect(rows()).toHaveLength(0);
    expect(within(card()).getByText(EMPTY)).toBeTruthy();
  });

  it("reads problems in a support session and says once that people are hidden", async () => {
    state.restricted = true;
    state.connections.peopleHidden = true;
    state.connections.problems = [problem("a"), problem("b")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls.length).toBeGreaterThan(0);
    expect(rows()).toHaveLength(2);
    expect(within(card()).getAllByText(PEOPLE_HIDDEN)).toHaveLength(1);
  });

  it("reads problems with Manage MCP servers on the project", async () => {
    state.scopes = ["mcp:write"];
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls.length).toBeGreaterThan(0);
    expect(rows()).toHaveLength(1);
    expect(within(card()).queryByText(PEOPLE_HIDDEN)).toBeNull();
  });

  it("reads nothing with organization admin alone", async () => {
    state.scopes = ["org:admin"];
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
  });

  it("reads problems when the organization setting is unreadable", async () => {
    // A role without org:read cannot read product features.
    state.scopes = ["mcp:write"];
    state.logsError = true;
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls.length).toBeGreaterThan(0);
    expect(rows()).toHaveLength(1);
  });

  it("shows no rows when the setting is unreadable and the answer says logging is off", async () => {
    state.scopes = ["mcp:write"];
    state.logsError = true;
    state.connections.loggingEnabled = false;
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(rows()).toHaveLength(0);
  });

  it("reads nothing with log:read on another project only", async () => {
    state.logReadProject = "project-a";
    state.projectId = "project-b";
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
  });

  it("reads nothing with logs off for the organization", async () => {
    state.logsEnabled = false;
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
    expect(rows()).toHaveLength(0);
  });

  it("shows the card's own rows with the flag off while permissions load", async () => {
    state.flag = "disabled";
    state.rbacLoading = true;
    state.failingTools = [failingTool];
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
    expect(rows()).toHaveLength(0);
    expect(items()).toHaveLength(1);
    expect(items()[0]).toContain("search");
  });

  it("shows the card's own rows with logs off while the flag loads", async () => {
    state.flag = "loading";
    state.logsEnabled = false;
    state.scopes = ["log:read", "org:admin"];
    state.signals = [criticalSignal];
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
    expect(rows()).toHaveLength(0);
    expect(items()).toEqual([expect.stringContaining("Agent reads secrets")]);
  });

  it("waits on the organization's logs setting and does not read problems while it loads", async () => {
    state.logsPending = true;
    state.connections.problems = [problem("a")];
    renderWidgets();
    await act(async () => {});
    expect(within(card()).getAllByTestId("skeleton").length).toBeGreaterThan(0);
    expect(state.connectionCalls).toHaveLength(0);
  });

  it("reads the problems again for another project", async () => {
    state.connections.problems = [problem("a")];
    const view = renderWidgets();
    await settled();
    expect(rows().map((l) => l.textContent)).toEqual([
      expect.stringContaining("Problem a"),
    ]);
    state.projectId = "project-2";
    state.projectSlug = "project-b";
    state.logReadProject = "project-2";
    state.connections.problems = [problem("b")];
    view.rerender();
    await waitFor(() =>
      expect(rows().map((l) => l.textContent)).toEqual([
        expect.stringContaining("Problem b"),
      ]),
    );
    expect(state.connectionCalls).toHaveLength(2);
    expect(state.connectionCalls[1]).toEqual(
      expect.objectContaining({ gramProject: "project-b" }),
    );
  });

  it("keeps the skeleton until a slow read answers", async () => {
    state.hold = { release: () => undefined };
    state.failingTools = [failingTool];
    state.connections.problems = [problem("a")];
    renderWidgets();
    await waitFor(() => expect(state.connectionCalls).toHaveLength(1));
    // Let every other source settle while the read is held.
    await waitFor(() =>
      expect(
        within(
          screen.getByRole("region", { name: "Most active" }),
        ).queryAllByTestId("skeleton"),
      ).toHaveLength(0),
    );
    await act(async () => {});
    expect(within(card()).getAllByTestId("skeleton").length).toBeGreaterThan(0);
    expect(within(card()).queryByText("search is failing")).toBeNull();
    await act(async () => {
      state.hold?.release();
    });
    await settled();
    expect(within(card()).getAllByRole("listitem")[0]!.textContent).toContain(
      "Problem a",
    );
  });

  it("drops rows from a read that later fails", async () => {
    state.connections.problems = [problem("a")];
    state.connections.total = 9;
    const { client } = renderWidgets();
    await settled();
    expect(rows().length).toBeGreaterThan(0);
    state.connections.ok = false;
    await act(async () => {
      await client.refetchQueries({
        queryKey: ["mcpConnectionHealth", "project-1"],
      });
    });
    await waitFor(() =>
      expect(within(card()).getByText(LOAD_ERROR)).toBeTruthy(),
    );
    expect(rows()).toHaveLength(0);
    expect(within(card()).queryByRole("link", { name: "View all" })).toBeNull();
  });

  it("keeps the card's own view when a read fails after an own-scope answer", async () => {
    state.connections.problems = [problem("a")];
    state.connections.viewerScope = "own";
    const { client } = renderWidgets();
    await settled();
    expect(within(card()).getByText(EMPTY)).toBeTruthy();
    state.connections.ok = false;
    await act(async () => {
      await client.refetchQueries({
        queryKey: ["mcpConnectionHealth", "project-1"],
      });
    });
    await settled();
    expect(within(card()).getByText(EMPTY)).toBeTruthy();
    expect(within(card()).queryByText(LOAD_ERROR)).toBeNull();
    expect(rows()).toHaveLength(0);
    expect(card().getAttribute("data-tooltip")).toBe(
      "High-risk signals, failing tools, and pending access requests from the last 7 days.",
    );
  });

  it("names connection problems in the tooltip only for viewers who get them", async () => {
    renderWidgets();
    await settled();
    expect(card().getAttribute("data-tooltip")).toMatch(
      /^People who can't connect/,
    );
    cleanup();
    resetConnectionHealthLatch();
    state.flag = "disabled";
    renderWidgets();
    await settled();
    expect(card().getAttribute("data-tooltip")).toBe(
      "High-risk signals, failing tools, and pending access requests from the last 7 days.",
    );
  });

  it("asks for the rows the card holds when the flag is on", async () => {
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toEqual([
      expect.objectContaining({
        listProjectSuspectedProblemsRequestBody: { limit: 5 },
      }),
    ]);
    expect(rows()).toHaveLength(1);
  });

  it.each([
    ["own scope", { viewerScope: "own" }],
    ["logging off", { loggingEnabled: false }],
  ])("shows no rows and no error for %s", async (_name, patch) => {
    state.connections = {
      ...state.connections,
      problems: [problem("a")],
      ...patch,
    };
    renderWidgets();
    await settled();
    expect(rows()).toHaveLength(0);
    expect(within(card()).queryByText(PARTIAL)).toBeNull();
    expect(within(card()).getByText(EMPTY)).toBeTruthy();
    expect(card().getAttribute("data-tooltip")).toBe(
      "High-risk signals, failing tools, and pending access requests from the last 7 days.",
    );
  });

  it.each([
    ["a not-found read as connection health off", 404],
    ["a forbidden read as a denial", 403],
  ])("treats %s, not as a failure", async (_name, status) => {
    state.scopes = ["log:read", "org:admin"];
    state.signals = ["1", "2", "3"].map((id) => ({
      ...criticalSignal,
      ruleId: `rule-${id}`,
      description: `Signal ${id}`,
    }));
    state.failingTools = ["a", "b", "c"].map((t) => ({
      ...failingTool,
      gramUrn: `tools:http:x:${t}`,
    }));
    state.connections.ok = false;
    state.connections.status = status;
    renderWidgets();
    await settled();
    expect(within(card()).getAllByRole("listitem")).toHaveLength(5);
    expect(within(card()).queryByText(PARTIAL)).toBeNull();
    expect(within(card()).queryByText(LOAD_ERROR)).toBeNull();
    expect(card().getAttribute("data-tooltip")).toBe(
      "High-risk signals, failing tools, and pending access requests from the last 7 days.",
    );
    await act(async () => {});
    expect(state.connectionCalls).toHaveLength(1);
  });

  it("gives problem rows no hint and keeps the card's own Ask hint", async () => {
    state.scopes = ["log:read", "org:admin"];
    state.signals = [criticalSignal];
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    const [problemRow] = rows();
    expect(within(problemRow!).queryByText(/›/)).toBeNull();
    expect(within(problemRow!).getByTitle(/^Problem a since/)).toBeTruthy();
    const signalRow = within(card()).getByRole("button", {
      name: /Agent reads secrets/,
    });
    expect(within(signalRow).getByText("Ask ›")).toBeTruthy();
  });

  it("sets the headline in medium weight and keeps since and its time together", async () => {
    state.scopes = ["log:read", "org:admin"];
    state.signals = [criticalSignal];
    state.connections.problems = [
      problem("a"),
      problem("b", {
        suspectedProblemRule: "one_person",
        since: new Date(2026, 10, 19, 16, 5),
      }),
    ];
    renderWidgets();
    await settled();
    const since = `since ${formatSince(today(9, 5).toISOString(), NOW)}`;
    const label = within(card()).getByTitle(`Problem a ${since}`);
    // A clamp could hide "since" under a long headline.
    expect(label.className).not.toContain("line-clamp");
    const headline = within(label).getByText("Problem a");
    expect(headline.className).toContain("font-medium");
    const when = within(label).getByText(since);
    expect(when.className).toContain("whitespace-nowrap");
    expect(when.className).not.toContain("font-medium");
    const oneDay = within(card()).getByTitle(/^Problem b since /);
    const oneDaySince = within(oneDay).getByText(/^since /);
    expect(oneDaySince.className).toContain("whitespace-nowrap");
    expect(oneDaySince.textContent).not.toContain("16:05");
    const own = within(card()).getByTitle("Agent reads secrets");
    expect(own.querySelector(".font-medium")).toBeNull();
    expect(own.textContent).toBe("Agent reads secrets");
    expect(own.className).toContain("line-clamp-3");
  });

  it("keeps the five-row card when the API says the viewer reads only their own logs", async () => {
    state.scopes = ["log:read", "org:admin"];
    state.signals = ["1", "2", "3"].map((id) => ({
      ...criticalSignal,
      ruleId: `rule-${id}`,
      description: `Signal ${id}`,
    }));
    state.failingTools = ["a", "b", "c"].map((t) => ({
      ...failingTool,
      gramUrn: `tools:http:x:${t}`,
    }));
    state.connections.viewerScope = "own";
    renderWidgets();
    await settled();
    expect(within(card()).getAllByRole("listitem")).toHaveLength(5);
  });

  it("shows no placeholder for zero problems", async () => {
    state.failingTools = [failingTool];
    renderWidgets();
    await settled();
    const list = within(card()).getAllByRole("listitem");
    expect(list).toHaveLength(1);
    expect(list[0]!.textContent).toContain("search is failing");
  });

  it("lists connection rows first, in the API's order, then the card's own", async () => {
    state.scopes = ["log:read", "org:admin"];
    state.signals = [criticalSignal];
    state.connections.problems = [
      problem("b", { server: { id: "srv-b", slug: "wiki" } }),
      problem("a", {
        suspectedProblemRule: "one_person",
        since: new Date(2026, 10, 19, 16, 5),
        server: { id: "srv-a", slug: "desk" },
      }),
    ];
    renderWidgets();
    await settled();
    expect(items()).toEqual([
      expect.stringContaining("Problem b since"),
      expect.stringContaining("Problem a since"),
      expect.stringContaining("Agent reads secrets"),
    ]);
    const links = rows();
    expect(links).toHaveLength(2);
    const headline = `Problem b since ${formatSince(today(9, 5).toISOString(), NOW)}`;
    expect(within(links[0]!).getByTitle(headline).textContent).toBe(headline);
    expect(within(links[0]!).getByText("Fact b")).toBeTruthy();
    expect(links[0]!.hasAttribute("title")).toBe(false);
    expect(links[0]!.textContent).toContain("today");
    expect(links[1]!.textContent).not.toContain("16:05");
  });

  it("links a problem the Overview cannot open to the page that lists it", async () => {
    state.connections.problems = [
      problem("on-server", {
        server: { id: "srv-1", slug: "wiki" },
        userSessionIssuerId: "iss-1",
      }),
      problem("no-slug", { server: { id: "srv-2" } }),
      problem("reserved-slug", { server: { id: "srv-3", slug: "add" } }),
    ];
    renderWidgets();
    await settled();
    // Without an MCP sign-in the panel cannot read it, so the row keeps its link.
    const hrefs = rows().map((l) => l.getAttribute("href") ?? "");
    const base = "/org/projects/project";
    expect(hrefs).toEqual([
      `${base}/mcp/srv-2/sessions?problem=no-slug`,
      `${base}/mcp/srv-3/sessions?problem=reserved-slug`,
    ]);
  });

  it("links a problem with no server or sign-in to the MCP Sign-in index", async () => {
    state.connections.problems = [problem("nowhere")];
    renderWidgets();
    await settled();
    expect(rows().map((l) => l.getAttribute("href"))).toEqual([
      "/org/projects/project/mcp-sessions",
    ]);
  });

  it("offers View all only when there are more problems than shown", async () => {
    state.connections.problems = ["1", "2", "3", "4", "5"].map((id) =>
      problem(id),
    );
    state.connections.total = 9;
    renderWidgets();
    await settled();
    expect(
      rows().filter((l) => l.textContent?.startsWith("Problem")),
    ).toHaveLength(5);
    const viewAll = within(card()).getByRole("link", { name: "View all" });
    expect(viewAll.getAttribute("href")).toBe(
      "/org/projects/project/mcp-sessions",
    );
  });

  it("keeps room for the card's own rows and offers View all for the problems cut", async () => {
    state.scopes = ["log:read", "org:admin"];
    state.signals = [criticalSignal];
    state.failingTools = [failingTool];
    state.connections.problems = ["1", "2", "3", "4", "5", "6"].map((id) =>
      problem(id),
    );
    renderWidgets();
    await settled();
    const list = items();
    expect(list).toHaveLength(5);
    expect(list.slice(0, 3)).toEqual(
      ["1", "2", "3"].map((id) =>
        expect.stringContaining(`Problem ${id} since`),
      ),
    );
    expect(list[3]).toContain("Agent reads secrets");
    expect(list[4]).toContain("search is failing");
    const viewAll = within(card()).getByRole("link", { name: "View all" });
    expect(viewAll.closest("ul")).toBeNull();
  });

  it("has no View all when every problem is shown", async () => {
    state.connections.problems = [problem("1"), problem("2")];
    renderWidgets();
    await settled();
    expect(within(card()).queryByRole("link", { name: "View all" })).toBeNull();
  });

  it("shows the load error, never an empty state, when the read fails and nothing else has rows", async () => {
    state.connections.ok = false;
    renderWidgets();
    await settled();
    expect(within(card()).getByText(LOAD_ERROR)).toBeTruthy();
    expect(within(card()).queryByText(EMPTY)).toBeNull();
  });

  it("keeps the card's own rows under the partial-load line when the read fails", async () => {
    state.connections.ok = false;
    state.failingTools = [failingTool];
    renderWidgets();
    await settled();
    expect(within(card()).getByText(PARTIAL)).toBeTruthy();
    expect(within(card()).getByText("search is failing")).toBeTruthy();
  });

  it("adds no partial-load line when the card's own source fails for a viewer with connection rows", async () => {
    state.scopes = ["log:read", "org:admin"];
    state.signalsFail = true;
    state.failingTools = [failingTool];
    state.connections.problems = [problem("a")];
    renderWidgets();
    await settled();
    expect(within(card()).queryByText(PARTIAL)).toBeNull();
    expect(items()).toEqual([
      expect.stringContaining("Problem a since"),
      expect.stringContaining("search is failing"),
    ]);
  });

  it("keeps main's card, with no partial-load line, when a source fails for a viewer without connection rows", async () => {
    state.flag = "disabled";
    state.scopes = ["org:admin"];
    state.signalsFail = true;
    state.failingTools = [failingTool];
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
    expect(within(card()).queryByText(PARTIAL)).toBeNull();
    expect(items()).toEqual([expect.stringContaining("search is failing")]);
  });

  it("shows the load error as before for an admin without connection rows whose risk signals fail", async () => {
    state.flag = "disabled";
    state.scopes = ["org:admin"];
    state.signalsFail = true;
    renderWidgets();
    await settled();
    expect(state.connectionCalls).toHaveLength(0);
    expect(within(card()).getByText(LOAD_ERROR)).toBeTruthy();
    expect(within(card()).queryByText(PARTIAL)).toBeNull();
  });
});

describe("Needs attention problem panel", () => {
  const address = () =>
    screen.getByRole("status", { name: "Address" }).textContent;
  const panel = () => screen.queryByRole("dialog");
  const base = "/org/projects/project";
  const problems = () => [
    problem("on-server", {
      server: { id: "srv-1", slug: "wiki" },
      userSessionIssuerId: "iss-1",
    }),
    problem("sign-in", {
      suspectedProblemPart: "speakeasy",
      userSessionIssuerId: "iss-1",
    }),
    problem("service", { userSessionIssuerId: "iss-2" }),
  ];
  const onServerLink = `${base}?problem=on-server&problemSignIn=iss-1&problemServer=srv-1`;
  const open = (headline: string) =>
    fireEvent.click(
      within(card()).getByRole("button", { name: new RegExp(headline) }),
    );

  it.each([
    ["on-server", "iss-1", "srv-1"],
    ["sign-in", "iss-1", ""],
    ["service", "iss-2", ""],
  ])(
    "opens %s in place, read where its page reads it",
    async (id, provider, server) => {
      state.connections.problems = problems();
      renderWidgets();
      await settled();
      expect(rows()).toHaveLength(0);
      open(`Problem ${id}`);
      const sheet = screen.getByRole("dialog", { name: `Problem ${id}` });
      expect(sheet.dataset.provider).toBe(provider);
      expect(sheet.dataset.server).toBe(server);
      expect(address()).toBe(
        `${base}?problem=${id}&problemSignIn=${provider}${server ? `&problemServer=${server}` : ""}`,
      );
    },
  );

  it("clears the address on close and keeps the Overview", async () => {
    state.connections.problems = problems();
    renderWidgets();
    await settled();
    open("Problem sign-in");
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(panel()).toBeNull();
    expect(address()).toBe(base);
  });

  it("closes on Back", async () => {
    state.connections.problems = problems();
    renderWidgets();
    await settled();
    open("Problem on-server");
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(panel()).toBeNull();
    expect(address()).toBe(base);
  });

  it("opens from the address on load", async () => {
    state.connections.problems = problems();
    renderWidgets(`${base}?problem=service`);
    await settled();
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.provider).toBe("iss-2"),
    );
  });

  it("finds a linked problem below the card's rows", async () => {
    state.connections.problems = problems();
    state.connections.total = 7;
    state.connections.more = [
      problem("deep", { userSessionIssuerId: "iss-3" }),
    ];
    renderWidgets(`${base}?problem=deep`);
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.provider).toBe("iss-3"),
    );
  });

  it.each([
    ["no longer listed", "gone", 3],
    ["no longer listed after a deeper read", "gone", 7],
    ["one the Overview cannot open", "nowhere", 3],
  ])("closes quietly for a problem %s", async (_name, id, total) => {
    state.connections.problems = [...problems(), problem("nowhere")];
    state.connections.total = total;
    renderWidgets(`${base}?problem=${id}`);
    await settled();
    await waitFor(() => expect(address()).toBe(base));
    expect(panel()).toBeNull();
  });

  it("closes quietly for a viewer who gets no problems", async () => {
    state.flag = "disabled";
    renderWidgets(`${base}?problem=sign-in`);
    await settled();
    await waitFor(() => expect(address()).toBe(base));
    expect(state.connectionCalls).toHaveLength(0);
  });

  it("sends Ask AI to the terminal with the context escaped, not to the dock", async () => {
    state.connections.problems = problems();
    renderWidgets();
    await settled();
    open("Problem sign-in");
    fireEvent.click(
      screen.getByRole("button", { name: "Ask AI to investigate" }),
    );
    expect(panel()).toBeNull();
    expect(state.dockOpened).toBe(0);
    expect(state.prompts).toEqual([
      {
        prompt:
          "<dashboard_context>\nPeople: &lt;b&gt;Ann&lt;/b&gt;\n</dashboard_context>\n\nWhy are they failing?",
        options: { newConversation: false },
      },
    ]);
  });

  // The sheet gives focus back to the row it finds by this mark.
  it("marks each problem row with its problem", async () => {
    state.connections.problems = problems();
    renderWidgets();
    await settled();
    const row = within(card()).getByRole("button", {
      name: /Problem on-server/,
    });
    expect(
      row.closest("[data-problem-row]")?.getAttribute("data-problem-row"),
    ).toBe("on-server");
  });

  it("moves focus to the terminal's message box after Ask AI", async () => {
    state.connections.problems = problems();
    const terminal = document.createElement("section");
    terminal.id = "home-terminal";
    const scrolled = vi.fn<() => void>();
    terminal.scrollIntoView = scrolled;
    const host = terminal.appendChild(document.createElement("div"));
    // A message being edited comes first and has its own box.
    const editor = document.createElement("textarea");
    editor.className = "aui-edit-composer-input";
    const composer = document.createElement("div");
    composer.className = "aui-composer-input";
    composer.setAttribute("contenteditable", "plaintext-only");
    composer.tabIndex = 0;
    host.attachShadow({ mode: "open" }).append(editor, composer);
    document.body.appendChild(terminal);
    try {
      renderWidgets();
      await settled();
      const row = within(card()).getByRole("button", {
        name: /Problem sign-in/,
      });
      fireEvent.click(row);
      fireEvent.click(
        screen.getByRole("button", { name: "Ask AI to investigate" }),
      );
      await waitFor(() =>
        expect(host.shadowRoot!.activeElement).toBe(composer),
      );
      expect(scrolled).toHaveBeenCalled();
    } finally {
      terminal.remove();
    }
  });

  it("closes when a refreshed list denies access", async () => {
    state.connections.problems = problems();
    const { client } = renderWidgets();
    await settled();
    fireEvent.click(
      within(card()).getByRole("button", { name: /Problem on-server/ }),
    );
    expect(panel()).toBeTruthy();
    state.connections.ok = false;
    state.connections.status = 403;
    await act(() => client.refetchQueries());
    await waitFor(() => {
      expect(panel()).toBeNull();
      expect(address()).toBe(base);
    });
  });

  it("closes when a refreshed list says the viewer reads only their own logs", async () => {
    state.connections.problems = problems();
    const { client } = renderWidgets();
    await settled();
    fireEvent.click(
      within(card()).getByRole("button", { name: /Problem on-server/ }),
    );
    state.connections.viewerScope = "own";
    await act(() => client.refetchQueries());
    await waitFor(() => {
      expect(panel()).toBeNull();
      expect(address()).toBe(base);
    });
  });

  it("closes when a refetch of cached details is refused", async () => {
    state.connections.problems = problems();
    const { client } = renderWidgets();
    await settled();
    const row = () =>
      within(card()).getByRole("button", { name: /Problem on-server/ });
    fireEvent.click(row());
    await waitFor(() => expect(state.detailCalls).toBe(1));
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await client.invalidateQueries({ refetchType: "none" });
    state.detailStatus = 403;
    fireEvent.click(row());
    await waitFor(() => expect(state.detailCalls).toBe(2));
    await waitFor(() => expect(address()).toBe(base));
    expect(panel()).toBeNull();
    // Dropping the refused detail starts no new read.
    await act(async () => {});
    expect(state.detailCalls).toBe(2);
  });

  it("lets a reopened problem finish revalidating after a refusal", async () => {
    state.connections.problems = problems();
    const { client } = renderWidgets();
    await settled();
    const row = () =>
      within(card()).getByRole("button", { name: /Problem on-server/ });
    fireEvent.click(row());
    await waitFor(() => expect(state.detailCalls).toBe(1));
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await client.invalidateQueries({ refetchType: "none" });
    state.detailStatus = 403;
    fireEvent.click(row());
    await waitFor(() => expect(panel()).toBeNull());
    await waitFor(() => expect(address()).toBe(base));
    // Access is back; the next read answers late.
    await client.invalidateQueries({ refetchType: "none" });
    state.detailStatus = 200;
    state.detailHold = { release: () => undefined };
    fireEvent.click(row());
    await waitFor(() => expect(state.detailCalls).toBe(3));
    await act(async () => {});
    expect(address()).toBe(onServerLink);
    expect(screen.getByRole("dialog").dataset.detail).toBe("none");
    await act(async () => state.detailHold!.release());
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.detail).toBe("shown"),
    );
  });

  it("shows no refused details when the next read fails", async () => {
    state.connections.problems = problems();
    const { client } = renderWidgets();
    await settled();
    const row = () =>
      within(card()).getByRole("button", { name: /Problem on-server/ });
    fireEvent.click(row());
    await waitFor(() => expect(state.detailCalls).toBe(1));
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await client.invalidateQueries({ refetchType: "none" });
    state.detailStatus = 403;
    fireEvent.click(row());
    await waitFor(() => expect(address()).toBe(base));
    await client.invalidateQueries({ refetchType: "none" });
    state.detailStatus = 503;
    fireEvent.click(row());
    await waitFor(() => expect(state.detailCalls).toBe(3));
    await act(async () => {});
    expect(address()).toBe(onServerLink);
    expect(screen.getByRole("dialog").dataset.detail).toBe("none");
  });

  it("keeps a shared link while a stale list refreshes", async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    renderWidgets(base, client);
    await settled();
    cleanup();
    await client.invalidateQueries({ refetchType: "none" });
    state.connections.problems = problems();
    state.hold = { release: () => undefined };
    renderWidgets(`${base}?problem=service`, client);
    await act(async () => {});
    expect(address()).toBe(`${base}?problem=service`);
    expect(panel()).toBeNull();
    await act(async () => state.hold!.release());
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.provider).toBe("iss-2"),
    );
  });

  it("reads a linked problem alongside the list and opens at once", async () => {
    state.connections.problems = problems();
    state.hold = { release: () => undefined };
    state.detailHold = { release: () => undefined };
    renderWidgets(`${base}?problem=service&problemSignIn=iss-2`);
    await waitFor(() => expect(state.detailCalls).toBe(1));
    // The list has not answered yet.
    expect(state.connectionCalls).toHaveLength(1);
    expect(state.detailRequests).toEqual([
      { userSessionIssuerId: "iss-2", serverId: undefined, id: "service" },
    ]);
    const sheet = screen.getByRole("dialog", { name: "Problem service" });
    expect(sheet.dataset.detail).toBe("none");
    await act(async () => state.hold!.release());
    await act(async () => state.detailHold!.release());
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.detail).toBe("shown"),
    );
    expect(state.detailCalls).toBe(1);
    expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-2`);
  });

  it("reads a linked problem on the server the link names", async () => {
    state.hold = { release: () => undefined };
    renderWidgets(onServerLink);
    await waitFor(() => expect(state.detailCalls).toBe(1));
    expect(state.detailRequests[0]).toEqual({
      userSessionIssuerId: "iss-1",
      serverId: "srv-1",
      id: "on-server",
    });
  });

  it("keeps a linked problem the list no longer has open, for its own read to answer", async () => {
    state.connections.problems = problems();
    renderWidgets(`${base}?problem=gone&problemSignIn=iss-1`);
    await settled();
    await act(async () => {});
    expect(screen.getByRole("dialog", { name: "Problem gone" })).toBeTruthy();
    expect(address()).toBe(`${base}?problem=gone&problemSignIn=iss-1`);
    expect(state.detailCalls).toBe(1);
  });

  it("reads a linked problem where the list places it", async () => {
    state.connections.problems = problems();
    renderWidgets(`${base}?problem=service&problemSignIn=iss-9`);
    await settled();
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.provider).toBe("iss-2"),
    );
    expect(state.detailRequests.at(-1)?.userSessionIssuerId).toBe("iss-2");
    // The address now says where the list placed it, so a copy reads it there.
    await waitFor(() =>
      expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-2`),
    );
  });

  it("looks a linked problem up below the card's rows and moves the link there", async () => {
    state.connections.problems = problems();
    state.connections.total = 7;
    state.connections.more = [
      problem("deep", { userSessionIssuerId: "iss-3" }),
    ];
    renderWidgets(
      `${base}?problem=deep&problemSignIn=iss-9&problemServer=srv-9`,
    );
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.provider).toBe("iss-3"),
    );
    expect(screen.getByRole("dialog").dataset.server).toBe("");
    await waitFor(() =>
      expect(address()).toBe(`${base}?problem=deep&problemSignIn=iss-3`),
    );
  });

  it("closes a linked problem when the deeper read denies the viewer", async () => {
    state.connections.problems = problems();
    state.connections.total = 7;
    state.connections.moreViewerScope = "own";
    renderWidgets(`${base}?problem=deep&problemSignIn=iss-3`);
    await waitFor(() => expect(address()).toBe(base));
    expect(panel()).toBeNull();
  });

  it("waits for the list when the link's place is refused, and opens where the list places it", async () => {
    state.connections.problems = problems();
    state.hold = { release: () => undefined };
    state.detailStatus = 404;
    renderWidgets(`${base}?problem=service&problemSignIn=iss-9`);
    await waitFor(() => expect(state.detailCalls).toBe(1));
    await act(async () => {});
    expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-9`);
    state.detailStatus = 200;
    await act(async () => state.hold!.release());
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.provider).toBe("iss-2"),
    );
    await waitFor(() =>
      expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-2`),
    );
  });

  it("keeps a link's place while a cached row that disagrees refreshes", async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    state.connections.problems = [
      problem("service", { userSessionIssuerId: "iss-old" }),
    ];
    renderWidgets(base, client);
    await settled();
    cleanup();
    await client.invalidateQueries({ refetchType: "none" });
    state.connections.problems = problems();
    state.hold = { release: () => undefined };
    renderWidgets(`${base}?problem=service&problemSignIn=iss-2`, client);
    await waitFor(() =>
      expect(state.detailRequests.at(-1)?.userSessionIssuerId).toBe("iss-2"),
    );
    await act(async () => {});
    expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-2`);
    expect(screen.getByRole("dialog").dataset.provider).toBe("iss-2");
    await act(async () => state.hold!.release());
    await act(async () => {});
    expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-2`);
    expect(
      state.detailRequests.some((r) => r.userSessionIssuerId === "iss-old"),
    ).toBe(false);
  });

  it("keeps a refused link's panel open while the list answers, and closes it when the list fails", async () => {
    state.connections.ok = false;
    state.hold = { release: () => undefined };
    state.detailStatus = 404;
    renderWidgets(`${base}?problem=service&problemSignIn=iss-9`);
    await waitFor(() => expect(state.detailCalls).toBe(1));
    await waitFor(() =>
      expect(screen.getByRole("dialog").dataset.locating).toBe("yes"),
    );
    expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-9`);
    await act(async () => state.hold!.release());
    await waitFor(() => expect(address()).toBe(base));
    expect(panel()).toBeNull();
  });

  it("closes when the link's place is refused and the list does not have it", async () => {
    state.connections.problems = problems();
    state.detailStatus = 404;
    renderWidgets(`${base}?problem=gone&problemSignIn=iss-9`);
    await settled();
    await waitFor(() => expect(address()).toBe(base));
    expect(panel()).toBeNull();
  });

  it("does not lend a link's place to an id-only entry in history", async () => {
    state.hold = { release: () => undefined };
    renderWidgets([
      `${base}?problem=gone`,
      `${base}?problem=gone&problemSignIn=iss-1`,
    ]);
    await waitFor(() => expect(panel()).toBeTruthy());
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(address()).toBe(`${base}?problem=gone`);
    expect(panel()).toBeNull();
  });

  it("replaces the history entry when it moves a link to the list's place", async () => {
    state.connections.problems = problems();
    renderWidgets([base, `${base}?problem=service&problemSignIn=iss-9`]);
    await waitFor(() =>
      expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-2`),
    );
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(address()).toBe(base);
  });

  it("closes a linked problem the list has but the Overview cannot open", async () => {
    state.connections.problems = [...problems(), problem("nowhere")];
    renderWidgets(`${base}?problem=nowhere&problemSignIn=iss-1`);
    await settled();
    await waitFor(() => expect(address()).toBe(base));
    expect(panel()).toBeNull();
  });

  it("closes a link whose place the API rejects", async () => {
    state.connections.problems = problems();
    state.detailStatus = 400;
    renderWidgets(`${base}?problem=gone&problemSignIn=not-an-id`);
    await waitFor(() => expect(address()).toBe(base));
    expect(panel()).toBeNull();
  });

  it("drops a place left without a problem and keeps the rest", async () => {
    renderWidgets(`${base}?problemSignIn=iss-1&problemServer=srv-1&tab=usage`);
    await waitFor(() => expect(address()).toBe(`${base}?tab=usage`));
  });

  it.each([
    ["while the flag loads", () => (state.flag = "loading")],
    ["while permissions load", () => (state.rbacLoading = true)],
  ])("reads no linked problem %s", async (_name, arrange) => {
    arrange();
    renderWidgets(`${base}?problem=service&problemSignIn=iss-2`);
    await act(async () => {});
    expect(state.detailCalls).toBe(0);
    expect(state.connectionCalls).toHaveLength(0);
    expect(panel()).toBeNull();
    expect(address()).toBe(`${base}?problem=service&problemSignIn=iss-2`);
  });

  it.each([
    ["with the flag off", () => (state.flag = "disabled")],
    ["without connection activity access", () => (state.scopes = [])],
    ["with logs off", () => (state.logsEnabled = false)],
  ])(
    "reads no linked problem %s and clears the link",
    async (_name, arrange) => {
      arrange();
      renderWidgets(`${base}?problem=service&problemSignIn=iss-2&tab=usage`);
      await waitFor(() => expect(address()).toBe(`${base}?tab=usage`));
      expect(state.detailCalls).toBe(0);
      expect(state.connectionCalls).toHaveLength(0);
      expect(panel()).toBeNull();
    },
  );

  it("drops an empty problem parameter and keeps the rest", async () => {
    renderWidgets(`${base}?problem=&tab=usage`);
    await waitFor(() => expect(address()).toBe(`${base}?tab=usage`));
  });

  it("keeps the card's own rows asking the terminal", async () => {
    state.scopes = ["log:read", "org:admin"];
    state.signals = [criticalSignal];
    state.connections.problems = problems();
    renderWidgets();
    await settled();
    fireEvent.click(
      within(card()).getByRole("button", { name: /Agent reads secrets/ }),
    );
    expect(panel()).toBeNull();
    expect(address()).toBe(base);
    expect(state.prompts).toHaveLength(1);
    expect(state.prompts[0]!.prompt).toContain("Agent reads secrets");
  });
});

describe("useConnectionProblems visibility", () => {
  it.each([
    ["visible", "an authorized answer", {}, {}],
    ["visible", "an authorized answer with no problems", {}, { problems: [] }],
    ["hidden", "an own-logs answer", {}, { viewerScope: "own" }],
    ["hidden", "a logging-off answer", {}, { loggingEnabled: false }],
    ["visible", "a failed read", {}, { ok: false }],
    ["hidden", "a not-found read", {}, { ok: false, status: 404 }],
    ["hidden", "a forbidden read", {}, { ok: false, status: 403 }],
    ["hidden", "logs off", { logsEnabled: false }, {}],
    ["hidden", "the flag off", { flag: "disabled" as const }, {}],
    ["hidden", "no log:read", { scopes: [] }, {}],
    ["pending", "the flag loading", { flag: "loading" as const }, {}],
    ["pending", "permissions loading", { rbacLoading: true }, {}],
    ["pending", "logs loading", { logsPending: true }, {}],
    [
      "hidden",
      "the flag off while permissions load",
      { flag: "disabled" as const, rbacLoading: true },
      {},
    ],
    [
      "hidden",
      "logs off while the flag loads",
      { flag: "loading" as const, logsEnabled: false },
      {},
    ],
  ])("is %s for %s", async (want, _name, patch, answer) => {
    Object.assign(state, patch);
    Object.assign(state.connections, { problems: [problem("a")] }, answer);
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    const { result } = renderHook(() => useConnectionProblems(5), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await waitFor(() =>
      expect(result.current.pending).toBe(want === "pending"),
    );
    expect(result.current.visible).toBe(want === "visible");
  });

  it("is visible while an eligible viewer's first read is in flight", async () => {
    state.hold = { release: () => undefined };
    const client = new QueryClient();
    const { result } = renderHook(() => useConnectionProblems(5), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    await act(async () => {});
    expect(result.current.pending).toBe(true);
    expect(result.current.visible).toBe(true);
  });
});
