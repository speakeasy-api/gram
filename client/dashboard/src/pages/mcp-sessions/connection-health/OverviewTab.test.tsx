import { cleanup, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { UserSessionIssuer } from "@gram/client/models/components/usersessionissuer.js";
import { OverviewTab } from "./OverviewTab";

const NOW = new Date("2026-12-10T12:00:00Z");

const state = vi.hoisted(() => ({
  denied: {} as Record<string, unknown>,
  attemptWindows: [] as { from: string; to: string }[],
  deniedWindows: [] as { from: string; to: string }[],
  activity: undefined as Record<string, unknown> | undefined,
}));

vi.mock("./api", async (original) => ({
  ...(await original<object>()),
  useRangeClock: () => [NOW, () => {}],
  useSuspectedProblems: () => ({ isPending: true }),
  useActiveKillswitches: () => ({
    killswitches: [],
    hasMore: false,
    isPending: false,
    isError: false,
  }),
  useDeniedClients: (_scope: unknown, window: { from: string; to: string }) => {
    state.deniedWindows.push(window);
    return state.denied;
  },
  useConnectionAttempts: (
    _scope: unknown,
    window: { from: string; to: string },
  ) => {
    state.attemptWindows.push(window);
    if (state.activity) return state.activity;
    return {
      isPending: false,
      isError: false,
      data: {
        pages: [{ attempts: [], loggingEnabled: true, viewerScope: "all" }],
      },
    };
  },
  useSignInSummary: () => ({
    isPending: false,
    isError: false,
    data: { loggingEnabled: true, viewerScope: "all", buckets: [] },
  }),
  useSessionActivity: () => ({ isPending: true }),
}));

vi.mock("@/routes", () => {
  const route = (name: string) => ({ href: (id: string) => `/${name}/${id}` });
  return {
    useRoutes: () => ({
      mcpSessions: {
        provider: {
          connectionLogs: route("logs"),
          mcpServers: route("servers"),
          connections: route("sessions"),
          settings: route("settings"),
        },
      },
    }),
    useOrgRoutes: () => ({ killswitch: { href: () => "/killswitch" } }),
  };
});
vi.mock("./SuspectedProblems", () => ({
  SuspectedProblems: () => null,
  ServiceProblemsNote: () => null,
  SIGN_IN_PROBLEMS_RULE: "same_server",
}));
vi.mock("./ProblemDetailSheet", () => ({ ProblemDetailSheet: () => null }));
vi.mock("./AttemptDetailSheet", () => ({ AttemptDetailSheet: () => null }));
vi.mock("@/pages/mcp-sign-in/issuerDisplay", () => ({
  authorizationServerModeLabel: () => "Speakeasy",
}));
vi.mock("../providers", () => ({
  effectiveClientAccessLabel: () => "Any app",
  selfRegistrationLabel: () => "On",
}));

const provider = {
  id: "provider_1",
  slug: "sign-in",
  sessionDurationHours: 24,
} as unknown as UserSessionIssuer;

function deniedClient(attempts: number, reason: string) {
  return {
    app: { name: "Cursor", family: "cursor" },
    reason,
    message: "Blocked.",
    attempts,
    people: 1,
    networks: 0,
    lastAt: "2026-12-10T11:00:00Z",
  };
}

function renderTab(url = "/") {
  render(
    <MemoryRouter initialEntries={[url]}>
      <OverviewTab provider={provider} />
    </MemoryRouter>,
  );
}

function section(title: RegExp) {
  return screen.getByRole("heading", { name: title }).closest("section")!;
}

function logsLink(title: RegExp) {
  const href = within(section(title))
    .getByRole("link", { name: /Open in Connection Logs/ })
    .getAttribute("href")!;
  return new URLSearchParams(href.split("?")[1] ?? "");
}

const days = (w: { from: string; to: string }) =>
  (Date.parse(w.to) - Date.parse(w.from)) / 86_400_000;

describe("OverviewTab ranges", () => {
  afterEach(() => {
    cleanup();
    state.denied = {};
    state.attemptWindows = [];
    state.deniedWindows = [];
    state.activity = undefined;
  });

  it("shows no previous range's activity while the selected range loads", () => {
    state.denied = { isPending: true };
    state.activity = {
      isPending: false,
      isError: false,
      isPlaceholderData: true,
      data: {
        pages: [{ attempts: [{}], loggingEnabled: false, viewerScope: "all" }],
      },
    };
    renderTab("/?range=1d");
    const activity = within(section(/Sign-in activity/));
    expect(activity.queryByRole("table")).toBeNull();
    expect(activity.queryByText(/needs logging/)).toBeNull();
    expect(activity.queryByText(/No sign-ins or renewals/)).toBeNull();
  });

  it.each([
    ["/", "7d", "last 7 days", 7],
    ["/?range=1d", null, "last 24 hours", 1],
    ["/?range=30d", "30d", "last 30 days", 30],
  ])(
    "at %s every section reads and links the selected range",
    (url, rangeParam, words, span) => {
      state.denied = {
        isPending: false,
        isError: false,
        isSuccess: true,
        data: { loggingEnabled: true, viewerScope: "all", clients: [] },
      };
      renderTab(url);

      expect(days(state.attemptWindows.at(-1)!)).toBe(span);
      expect(days(state.deniedWindows.at(-1)!)).toBe(span);

      expect(
        within(section(/Sign-in activity/)).getByText(
          `No sign-ins or renewals in the ${words}.`,
        ),
      ).toBeTruthy();
      expect(
        within(section(/Denied clients/)).getByText(
          `No apps refused in the ${words}.`,
        ),
      ).toBeTruthy();
      expect(
        screen.getByText(`No sign-ins or renewals in the ${words}`),
      ).toBeTruthy();

      const activity = logsLink(/Sign-in activity/);
      expect(activity.get("range")).toBe(rangeParam);
      expect(activity.get("step")).toBe("sign_in,sign_in_renewal");

      const denied = logsLink(/Denied clients/);
      expect(denied.get("range")).toBe(rangeParam);
      expect(denied.get("outcome")).toBe("blocked");
      expect(denied.get("step")).toBe("connect,sign_in,sign_in_renewal");
      expect(denied.get("message")).toBe(
        "cimd_admission_denied,ai_tool_blocked,client_not_cimd,registration_disabled",
      );
    },
  );

  it("states the refused attempts the link opens", () => {
    state.denied = {
      isPending: false,
      isError: false,
      isSuccess: true,
      data: {
        loggingEnabled: true,
        viewerScope: "all",
        clients: [
          deniedClient(3, "ai_tool_blocked"),
          deniedClient(4, "client_not_cimd"),
        ],
      },
    };
    renderTab("/?range=1d");
    const denied = section(/Denied clients · 2/);
    expect(
      within(denied).getByText("7 attempts refused in the last 24 hours."),
    ).toBeTruthy();
  });

  it("drops the attempt total when the list is at the API's cap", () => {
    state.denied = {
      isPending: false,
      isError: false,
      isSuccess: true,
      data: {
        loggingEnabled: true,
        viewerScope: "all",
        clients: Array.from({ length: 50 }, (_, i) => ({
          ...deniedClient(1, "ai_tool_blocked"),
          app: { name: `App ${i}`, family: `app${i}` },
        })),
      },
    };
    renderTab();
    const denied = section(/Denied clients · 50$/);
    expect(
      within(denied).getByText(
        "Showing the 50 most recent apps and reasons refused in the last 7 days.",
      ),
    ).toBeTruthy();
    expect(within(denied).queryByText(/attempts refused/)).toBeNull();
  });

  it("tells a viewer of their own attempts that only theirs are counted", () => {
    state.denied = {
      isPending: false,
      isError: false,
      isSuccess: true,
      data: { loggingEnabled: true, viewerScope: "own", clients: [] },
    };
    renderTab("/?range=30d");
    expect(
      within(section(/Denied clients/)).getByText(
        "None of your apps were refused in the last 30 days.",
      ),
    ).toBeTruthy();
  });

  it("shows a placeholder while denied clients load", () => {
    state.denied = { isPending: true, isError: false, isSuccess: false };
    renderTab();
    const denied = section(/Denied clients/);
    expect(within(denied).queryByText(/refused in the/)).toBeTruthy();
    expect(within(denied).queryByRole("table")).toBeNull();
  });

  it("keeps Denied clients visible when logging is off", () => {
    state.denied = {
      isPending: false,
      isError: false,
      isSuccess: true,
      data: { loggingEnabled: false, viewerScope: "all" },
    };
    renderTab();
    expect(
      within(section(/Denied clients/)).getByText(
        "Denied clients need logging, which is off for this organization.",
      ),
    ).toBeTruthy();
  });

  it("says when denied clients fail to load", () => {
    state.denied = { isPending: false, isError: true, isSuccess: false };
    renderTab();
    expect(
      within(section(/Denied clients/)).getByText(
        "Couldn't load denied clients.",
      ),
    ).toBeTruthy();
  });
});
