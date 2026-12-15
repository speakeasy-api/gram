import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { LauncherCandidate } from "./candidates/types";

const palette = vi.hoisted(() => ({
  isOpen: true,
  close: vi.fn(),
  actions: [] as unknown[],
  contextBadge: null,
}));

/** Which shell the palette opens in; reset to the project shell per test. */
const slugs = vi.hoisted(() => ({
  orgSlug: "acme" as string | undefined,
  projectSlug: "widgets" as string | undefined,
}));

const mocks = vi.hoisted(() => ({
  assistantsAvailable: true,
  candidates: [] as unknown[],
  capture: vi.fn(),
  prefilter: vi.fn(),
  rank: vi.fn(),
  launcherOptions: [] as Array<{
    query: string;
    enabled: boolean;
    inProject: boolean;
    resourceSearchPending: boolean;
  }>,
}));

vi.mock("@/contexts/CommandPalette", () => ({
  useCommandPalette: () => palette,
}));
vi.mock("@/contexts/Sdk", () => ({
  useSlugs: () => slugs,
}));
vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project_1" }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasScope: () => true }),
}));
vi.mock("@/hooks/useAssistantsAvailability", () => ({
  useAssistantsAvailable: () => mocks.assistantsAvailable,
  useProjectAssistantAvailable: () => mocks.assistantsAvailable,
}));
vi.mock("@/contexts/Telemetry", () => ({
  useTelemetry: () => ({ capture: mocks.capture }),
}));
vi.mock("./recentlyVisited", () => ({
  useRecentsUserId: () => "user_1",
}));
vi.mock("./candidates", () => ({
  useLauncherCandidates: (options: {
    query: string;
    enabled: boolean;
    inProject: boolean;
    resourceSearchPending: boolean;
  }) => {
    mocks.launcherOptions.push(options);
    return mocks.candidates;
  },
}));
vi.mock("./ranker", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./ranker")>();
  return {
    ...actual,
    prefilter: (...args: Parameters<typeof actual.prefilter>) => {
      mocks.prefilter(...args);
      return actual.prefilter(...args);
    },
    rank: (...args: Parameters<typeof actual.rank>) => {
      mocks.rank(...args);
      return actual.rank(...args);
    },
  };
});
import { CommandPalette } from "./CommandPalette";

const runSettings = vi.fn();
const runSlack = vi.fn();
const runSessions = vi.fn();

function candidate(
  overrides: Partial<LauncherCandidate> & Pick<LauncherCandidate, "id">,
): LauncherCandidate {
  return {
    kind: "page",
    title: overrides.id,
    detail: "Page",
    keywords: [],
    verbs: ["open"],
    group: "Pages",
    run: () => {},
    ...overrides,
  };
}

const SETTINGS = candidate({
  id: "action:settings",
  title: "Settings",
  group: "Pages",
  run: runSettings,
});

const SLACK = candidate({
  id: "mcp:slack",
  kind: "mcp_server",
  title: "Slack",
  detail: "MCP server · enabled",
  keywords: ["mcp", "slack"],
  verbs: ["open", "disable"],
  group: "MCP Servers",
  run: runSlack,
});

const SESSIONS = candidate({
  id: "action:sessions",
  title: "Sessions",
  group: "Pages",
  run: runSessions,
});

// The candidate hook yields projects in both shells; which shell shows them
// while idle is the palette's call, so the tests here are about that.
const WIDGETS = candidate({
  id: "project:project-widgets",
  kind: "project",
  title: "Widgets",
  detail: "Project",
  keywords: ["project", "Widgets", "widgets", "project-widgets"],
  icon: "folder",
  group: "Projects",
});

const input = () =>
  screen.getByPlaceholderText("Ask AI or search resources and pages…");

beforeEach(() => {
  mocks.assistantsAvailable = true;
  slugs.orgSlug = "acme";
  slugs.projectSlug = "widgets";
  mocks.candidates = [SETTINGS, SLACK];
  mocks.capture.mockReset();
  mocks.prefilter.mockReset();
  mocks.rank.mockReset();
  mocks.launcherOptions = [];
  palette.isOpen = true;
  palette.close.mockReset();
  runSettings.mockReset();
  runSlack.mockReset().mockResolvedValue(undefined);
  runSessions.mockReset();
});

afterEach(cleanup);

describe("CommandPalette", () => {
  it.each(["a", "é", ".", "ab"])(
    "debounces resource query %s for 200ms without imposing source minimum lengths",
    async (query) => {
      vi.useFakeTimers();
      try {
        render(<CommandPalette />);
        fireEvent.change(input(), { target: { value: query } });
        expect(mocks.launcherOptions.at(-1)?.resourceSearchPending).toBe(
          query.length >= 2,
        );
        expect(mocks.launcherOptions.at(-1)?.query).toBe("");
        await act(async () => {
          vi.advanceTimersByTime(199);
        });
        expect(mocks.launcherOptions.at(-1)?.query).toBe("");
        await act(async () => {
          vi.advanceTimersByTime(1);
        });
        expect(mocks.launcherOptions.at(-1)?.query).toBe(query);
        expect(mocks.launcherOptions.at(-1)?.resourceSearchPending).toBe(false);

        fireEvent.change(input(), { target: { value: " " } });
        expect(mocks.launcherOptions.at(-1)?.query).toBe("");
        await act(async () => {
          vi.advanceTimersByTime(200);
        });
        expect(mocks.launcherOptions.at(-1)?.query).toBe("");
      } finally {
        vi.useRealTimers();
      }
    },
  );

  it("captures one performance event per open under StrictMode", () => {
    const view = render(
      <StrictMode>
        <CommandPalette />
      </StrictMode>,
    );

    palette.isOpen = false;
    view.rerender(
      <StrictMode>
        <CommandPalette />
      </StrictMode>,
    );
    view.rerender(
      <StrictMode>
        <CommandPalette />
      </StrictMode>,
    );

    expect(mocks.capture).toHaveBeenCalledOnce();
    expect(mocks.capture).toHaveBeenCalledWith(
      "command_palette_open_performance",
      expect.objectContaining({
        cache_state: "warm",
        ranking_invocation_count: 0,
        scope: "project",
      }),
    );

    palette.isOpen = true;
    view.rerender(
      <StrictMode>
        <CommandPalette />
      </StrictMode>,
    );
    palette.isOpen = false;
    view.rerender(
      <StrictMode>
        <CommandPalette />
      </StrictMode>,
    );

    expect(mocks.capture).toHaveBeenCalledTimes(2);
  });

  it("only ranks meaningful queries across updates and reopen", async () => {
    const view = render(<CommandPalette />);

    expect(mocks.prefilter).not.toHaveBeenCalled();
    expect(mocks.rank).not.toHaveBeenCalled();

    mocks.candidates = [SETTINGS, SLACK, SESSIONS];
    view.rerender(<CommandPalette />);
    await userEvent.type(input(), "   ");
    mocks.candidates = [SETTINGS, SLACK];
    view.rerender(<CommandPalette />);

    expect(mocks.prefilter).not.toHaveBeenCalled();
    expect(mocks.rank).not.toHaveBeenCalled();

    fireEvent.change(input(), { target: { value: "   s" } });

    expect(mocks.prefilter).toHaveBeenCalledOnce();
    expect(mocks.prefilter).toHaveBeenLastCalledWith("s", mocks.candidates);
    expect(mocks.rank).toHaveBeenCalledOnce();

    await userEvent.clear(input());
    mocks.candidates = [SETTINGS, SLACK];
    view.rerender(<CommandPalette />);

    expect(mocks.prefilter).toHaveBeenCalledOnce();
    expect(mocks.rank).toHaveBeenCalledOnce();

    palette.isOpen = false;
    view.rerender(<CommandPalette />);
    palette.isOpen = true;
    view.rerender(<CommandPalette />);

    expect(mocks.prefilter).toHaveBeenCalledOnce();
    expect(mocks.rank).toHaveBeenCalledOnce();

    fireEvent.change(input(), { target: { value: "slack" } });

    expect(mocks.prefilter).toHaveBeenCalledTimes(2);
    expect(mocks.prefilter).toHaveBeenLastCalledWith("slack", mocks.candidates);
    expect(mocks.rank).toHaveBeenCalledTimes(2);
  });

  it("offers the Project Assistant for a query that matches nothing", async () => {
    render(<CommandPalette />);

    await userEvent.type(input(), "zzzzznomatch");

    const row = screen.getByRole("option", { name: /Ask Project Assistant/ });
    expect(row.textContent).toContain("“zzzzznomatch”");
  });

  it("does not offer the Project Assistant on a deployment without assistants", async () => {
    mocks.assistantsAvailable = false;
    render(<CommandPalette />);

    // The placeholder drops "Ask AI" along with the assistant row.
    await userEvent.type(
      screen.getByPlaceholderText("Search resources and pages…"),
      "zzzzznomatch",
    );

    expect(
      screen.queryByRole("option", { name: /Ask Project Assistant/ }),
    ).toBeNull();
  });

  // The palette used to fall back to page navigation alone at the org level,
  // leaving no way to reach a project from it (S-1028).
  it("offers projects at the organization level", () => {
    slugs.projectSlug = undefined;
    mocks.candidates = [SETTINGS, WIDGETS];
    render(<CommandPalette />);

    // The row's accessible name carries its detail line too ("Widgets Project").
    expect(screen.getByRole("option", { name: /Widgets/ })).toBeTruthy();
    expect(
      screen.getByPlaceholderText("Search projects and pages…"),
    ).toBeTruthy();
    const headings = Array.from(
      document.body.querySelectorAll("[cmdk-group-heading]"),
    ).map((h) => h.textContent);
    expect(headings).toEqual(["Projects", "Pages"]);
  });

  // Inside a project the projects are a switcher, not the palette's main
  // job: they wait for a query so the idle list isn't headed by the projects
  // you aren't in.
  it("offers projects inside a project only once there is a query", async () => {
    mocks.candidates = [SETTINGS, WIDGETS];
    render(<CommandPalette />);

    expect(screen.queryByRole("option", { name: /Widgets/ })).toBeNull();

    await userEvent.type(input(), "widgets");

    expect(screen.getByRole("option", { name: /Widgets/ })).toBeTruthy();
  });

  it("clears the query on the first Escape instead of closing", async () => {
    render(<CommandPalette />);

    await userEvent.type(input(), "sett");
    await userEvent.keyboard("{Escape}");

    expect((input() as HTMLInputElement).value).toBe("");
    expect(palette.close).not.toHaveBeenCalled();
  });

  // Rendering treats whitespace-only input as no query, so Escape must too:
  // otherwise the first press is swallowed clearing spaces nobody can see.
  it("closes on the first Escape when the query is only whitespace", async () => {
    render(<CommandPalette />);

    await userEvent.type(input(), "   ");
    await userEvent.keyboard("{Escape}");

    expect(palette.close).toHaveBeenCalled();
  });

  it("runs an open row on the first Enter and closes", async () => {
    render(<CommandPalette />);

    await userEvent.type(input(), "sett");
    await userEvent.keyboard("{Enter}");

    expect(runSettings).toHaveBeenCalledWith("open");
    expect(palette.close).toHaveBeenCalled();
    expect(screen.queryByText(/confirm/)).toBeNull();
  });

  it.each(["scan results", "AI Detections"])(
    "selects and opens the exact page before a detection named %s",
    async (query) => {
      const openPage = vi.fn();
      const openDetection = vi.fn();
      mocks.candidates = [
        candidate({
          id: "ai_detection:assistant:custom",
          kind: "ai_detection",
          title: query,
          run: openDetection,
        }),
        candidate({
          id: "action:nav-page-shadow-mcp?tab=ai",
          kind: "page",
          title: "AI Detections",
          keywords: ["scan results"],
          run: openPage,
        }),
      ];
      render(<CommandPalette />);
      await userEvent.type(input(), query);
      expect(
        screen.getByRole("option", { selected: true }).textContent,
      ).toContain("AI Detections");
      await userEvent.keyboard("{Enter}");
      expect(openPage).toHaveBeenCalledWith("open");
      expect(openDetection).not.toHaveBeenCalled();
    },
  );

  it("keeps Guardrails selected when an exact detection arrives late", async () => {
    const openPage = vi.fn();
    const openDetection = vi.fn();
    const page = candidate({
      id: "action:nav-page-guardrails",
      title: "Guardrails",
      run: openPage,
    });
    mocks.candidates = [page];
    const view = render(<CommandPalette />);
    await userEvent.type(input(), "guardrails");
    expect(
      screen.getByRole("option", { selected: true }).textContent,
    ).toContain("Guardrails");
    mocks.candidates = [
      page,
      candidate({
        id: "ai_detection:assistant:guardrails",
        kind: "ai_detection",
        title: "Custom tool",
        run: openDetection,
      }),
    ];
    view.rerender(<CommandPalette />);
    expect(
      screen.getByRole("option", { selected: true }).textContent,
    ).toContain("Guardrails");
    await userEvent.keyboard("{Enter}");
    expect(openPage).toHaveBeenCalledWith("open");
    expect(openDetection).not.toHaveBeenCalled();
  });

  it("selects the exact cursor ID before the detection named Cursor", async () => {
    const openId = vi.fn();
    const openName = vi.fn();
    mocks.candidates = [
      candidate({
        id: "ai_detection:assistant:custom-editor",
        kind: "ai_detection",
        title: "Cursor",
        run: openName,
      }),
      candidate({
        id: "ai_detection:assistant:cursor",
        kind: "ai_detection",
        title: "Long custom editor name",
        keywords: ["cursor"],
        run: openId,
      }),
    ];
    render(<CommandPalette />);
    await userEvent.type(input(), "cursor");
    expect(
      screen.getByRole("option", { selected: true }).textContent,
    ).toContain("Long custom editor name");
    await userEvent.keyboard("{Enter}");
    expect(openId).toHaveBeenCalledWith("open");
    expect(openName).not.toHaveBeenCalled();
  });

  // Search results stay flat so fuzzy order is not disturbed by display groups.
  it("renders fuzzy-ranked rows flat without group headings", async () => {
    mocks.candidates = [SETTINGS, SLACK, SESSIONS];
    render(<CommandPalette />);

    await userEvent.type(input(), "s");

    const titles = screen
      .getAllByRole("option")
      .map((o) => o.textContent ?? "")
      .filter((text) => !text.includes("Ask Project Assistant"));
    expect(titles[0]).toContain("Slack");
    expect(titles[1]).toContain("Sessions");
    expect(titles[2]).toContain("Settings");
    const headings = Array.from(
      document.body.querySelectorAll("[cmdk-group-heading]"),
    ).map((h) => h.textContent);
    expect(headings).not.toContain("Pages");
    expect(headings).not.toContain("MCP Servers");

    await userEvent.keyboard("{ArrowDown}");
    expect(
      screen.getByRole("option", { selected: true }).textContent,
    ).toContain("Sessions");
  });

  it("bounds broad searches before mounting result rows", async () => {
    slugs.projectSlug = undefined;
    mocks.candidates = Array.from({ length: 100 }, (_, index) =>
      candidate({
        id: `catalog:linear-${index}`,
        kind: "catalog",
        title: `Linear integration ${index.toString().padStart(3, "0")}`,
        detail: "Catalog entry",
        group: "MCP Catalog",
      }),
    );
    render(<CommandPalette />);

    fireEvent.change(
      screen.getByPlaceholderText("Search projects and pages…"),
      { target: { value: "linear" } },
    );

    expect(screen.getAllByRole("option")).toHaveLength(40);
    expect(screen.getByText("Linear integration 000")).not.toBeNull();
    expect(screen.queryByText("Linear integration 040")).toBeNull();
    expect(
      screen.getByText(
        "Showing top 40 of 100 results. Refine your search to see more.",
      ),
    ).not.toBeNull();
  });

  it("keeps group headings for the idle list", () => {
    mocks.candidates = [SETTINGS, SLACK, SESSIONS];
    render(<CommandPalette />);

    const headings = Array.from(
      document.body.querySelectorAll("[cmdk-group-heading]"),
    ).map((h) => h.textContent);
    expect(headings).toContain("Pages");
  });
});
