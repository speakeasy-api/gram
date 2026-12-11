import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { MemoryRouter, useSearchParams } from "react-router";
import { TooltipProvider } from "@/components/ui/Tooltip";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AttemptDetailSheet } from "./AttemptDetailSheet";
import { AttemptsTable } from "./AttemptsTable";
import { PROBLEM_LINK_PARAMS } from "./filters";
import { ProblemDetailSheet } from "./ProblemDetailSheet";
import { SuspectedProblems } from "./SuspectedProblems";
import type {
  AttemptRow,
  ListSuspectedProblemsResponse,
  SuspectedProblem,
} from "./types";

vi.mock("./AskAiButton", () => ({ AskAiButton: () => null }));
vi.mock("@/routes", () => ({ useRoutes: () => ({}) }));
vi.mock("./api", async (original) => ({
  ...(await original<object>()),
  useSuspectedProblem: () => ({ data: undefined, isPending: true }),
  useAttemptHere: () => ({
    query: { data: undefined },
    attempt: undefined,
    elsewhere: false,
    failed: false,
    isPending: true,
    retry: () => {},
  }),
}));

const NOW = new Date("2026-11-20T12:00:00Z");

const problem = {
  id: "p1",
  part: "service",
  headline: "Sign-in fails",
  fact: "",
  since: "2026-11-20T10:00:00Z",
  lastFailedAt: "2026-11-20T11:00:00Z",
  peopleCount: 2,
  scope: { kind: "server", id: "srv_1", name: "Docs" },
  rule: "same_server",
  filters: { from: "2026-11-20T09:45:00Z" },
} as unknown as SuspectedProblem;

const attempt: AttemptRow = {
  id: "ref_1",
  time: "2026-11-20T11:30:00Z",
  firstStartedAt: "2026-11-20T11:30:00Z",
  count: 1,
  outcome: "failed",
  step: "sign_in",
  app: { family: "", name: "Unlisted app" },
};

const problems = {
  data: {
    problems: [problem, { ...problem, id: "p2", headline: "Token expired" }],
    problemsTotal: 2,
    loggingEnabled: true,
    viewerScope: "all",
  } as unknown as ListSuspectedProblemsResponse,
  isPending: false,
  isError: false,
  error: null,
} as const;

function Page() {
  const [params, setParams] = useSearchParams();
  const set = (key: string, value: string | null) =>
    setParams((prev) => {
      const next = new URLSearchParams(prev);
      if (value) next.set(key, value);
      else next.delete(key);
      return next;
    });
  return (
    <TooltipProvider>
      <button type="button">Elsewhere</button>
      <SuspectedProblems
        query={problems}
        now={NOW}
        onOpen={(p) => set("problem", p.id)}
      />
      <AttemptsTable
        rows={[attempt]}
        now={NOW}
        onOpen={(row) => set("attempt", row.id)}
      />
      <ProblemDetailSheet
        id={params.get("problem")}
        providerId="provider_1"
        now={NOW}
        onClose={() =>
          // As the Project Overview's panel does, closing drops where the link read it too.
          setParams((prev) => {
            const next = new URLSearchParams(prev);
            for (const key of PROBLEM_LINK_PARAMS) next.delete(key);
            return next;
          })
        }
      />
      <AttemptDetailSheet
        reference={params.get("attempt")}
        providerId="provider_1"
        onClose={() => set("attempt", null)}
      />
    </TooltipProvider>
  );
}

function renderPage(url = "/") {
  render(
    <MemoryRouter initialEntries={[url]}>
      <Page />
    </MemoryRouter>,
  );
}

// Queried directly: an open sheet hides the page from role queries.
const problemRow = () =>
  document.querySelector<HTMLElement>('[data-problem-row="p1"]')!;
const attemptRow = () =>
  document.querySelector<HTMLElement>('[data-attempt-row="ref_1"]')!;

const sheets = [
  ["problem", "?problem=p1", problemRow],
  ["attempt", "?attempt=ref_1", attemptRow],
] as const;

afterEach(cleanup);

describe("closing a connection health sheet", () => {
  describe.each(sheets)("the %s sheet", (_name, link, row) => {
    it.each([
      [
        "Escape",
        (user: ReturnType<typeof userEvent.setup>) => user.keyboard("{Escape}"),
      ],
      [
        "the close button",
        (user: ReturnType<typeof userEvent.setup>) =>
          user.click(screen.getByRole("button", { name: "Close" })),
      ],
    ])(
      "gives focus back to the row opened by keyboard, after %s",
      async (_how, close) => {
        const user = userEvent.setup();
        renderPage();
        row().focus();
        await user.keyboard("{Enter}");
        await screen.findByRole("dialog");
        expect(row().contains(document.activeElement)).toBe(false);
        await close(user);
        await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
        await waitFor(() => expect(document.activeElement).toBe(row()));
      },
    );

    it.each([
      [
        "Escape",
        (user: ReturnType<typeof userEvent.setup>) => user.keyboard("{Escape}"),
      ],
      [
        "the close button",
        (user: ReturnType<typeof userEvent.setup>) =>
          user.click(screen.getByRole("button", { name: "Close" })),
      ],
    ])(
      "focuses the listed row when opened from a link, after %s",
      async (_how, close) => {
        const user = userEvent.setup();
        renderPage(`/${link}`);
        await screen.findByRole("dialog");
        await close(user);
        await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
        await waitFor(() => expect(document.activeElement).toBe(row()));
      },
    );
  });

  it("focuses the row of the problem the link opened, not the first", async () => {
    const user = userEvent.setup();
    renderPage("/?problem=p2");
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() =>
      expect(document.activeElement).toBe(
        document.querySelector('[data-problem-row="p2"]'),
      ),
    );
  });

  it("focuses the linked row when the link also says where to read it", async () => {
    const user = userEvent.setup();
    renderPage("/?problem=p2&problemSignIn=provider_1&problemServer=srv_1");
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() =>
      expect(document.activeElement).toBe(
        document.querySelector('[data-problem-row="p2"]'),
      ),
    );
  });

  it("keeps focus in a sheet that stays open", async () => {
    const user = userEvent.setup();
    renderPage("/?problem=p1&attempt=ref_1");
    await waitFor(() =>
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(2),
    );
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1),
    );
    await new Promise<void>((resolve) => {
      setTimeout(resolve, 20);
    });
    expect(document.activeElement).not.toBe(attemptRow());
    expect(document.activeElement).not.toBe(problemRow());
  });

  it("focuses the row after a pointer click that left focus elsewhere", async () => {
    const user = userEvent.setup();
    renderPage();
    screen.getByRole("button", { name: "Elsewhere" }).focus();
    fireEvent.click(problemRow());
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(problemRow()));
  });

  it("focuses the list's first row when a link opens a problem it does not show", async () => {
    const user = userEvent.setup();
    renderPage("/?problem=unlisted");
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(problemRow()));
  });

  it("leaves focus alone once the sheet has led to another page", async () => {
    const user = userEvent.setup();
    const start = window.location.pathname;
    renderPage("/?problem=p1");
    await screen.findByRole("dialog");
    window.history.pushState(null, "", "/another-page");
    try {
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await new Promise<void>((resolve) => {
        setTimeout(resolve, 20);
      });
      expect(document.activeElement).not.toBe(problemRow());
    } finally {
      window.history.pushState(null, "", start);
    }
  });

  it("leaves focus alone once the sheet has changed the filters", async () => {
    const user = userEvent.setup();
    const start = window.location.href;
    window.history.pushState(null, "", "/?attempt=ref_1");
    renderPage("/?attempt=ref_1");
    await screen.findByRole("dialog");
    window.history.pushState(null, "", "/?outcome=failed");
    try {
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await new Promise<void>((resolve) => {
        setTimeout(resolve, 20);
      });
      expect(document.activeElement).not.toBe(attemptRow());
    } finally {
      window.history.pushState(null, "", start);
    }
  });

  it("skips a hidden matching row for the control that opened it", async () => {
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <ul hidden>
          <li data-problem-row="unlisted" tabIndex={0}>
            Hidden
          </li>
        </ul>
        <Standalone />
      </MemoryRouter>,
    );
    // A browser does not focus a hidden element; jsdom does.
    document.querySelector<HTMLElement>(
      '[data-problem-row="unlisted"]',
    )!.focus = () => {};
    const open = screen.getByRole("button", { name: "Open" });
    open.focus();
    await user.keyboard("{Enter}");
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(open));
  });

  it("goes back to the control that opened it when no row lists the problem", async () => {
    const user = userEvent.setup();
    render(<Standalone />);
    const open = screen.getByRole("button", { name: "Open" });
    open.focus();
    await user.keyboard("{Enter}");
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(open));
  });
});

it("focuses the button in a listed row that is not itself focusable", async () => {
  const user = userEvent.setup();
  render(
    <MemoryRouter>
      <ul>
        <li data-problem-row="p9">
          <button type="button">Row</button>
        </li>
      </ul>
      <Standalone initial="p9" />
    </MemoryRouter>,
  );
  await screen.findByRole("dialog");
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  await waitFor(() => expect(document.activeElement?.textContent).toBe("Row"));
});

function Standalone({ initial = null }: { initial?: string | null }) {
  const [id, setId] = useState<string | null>(initial);
  return (
    <>
      <button type="button" onClick={() => setId("unlisted")}>
        Open
      </button>
      <ProblemDetailSheet
        id={id}
        providerId="provider_1"
        now={NOW}
        onClose={() => setId(null)}
      />
    </>
  );
}
