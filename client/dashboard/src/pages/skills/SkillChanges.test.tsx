import { TooltipProvider } from "@/components/ui/Tooltip";
import type { SkillChangeRequest } from "@gram/client/models/components/skillchangerequest.js";
import {
  cleanup,
  fireEvent,
  render as renderRaw,
  screen,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import SkillChanges from "./SkillChanges";

type ListState = {
  changeRequests: SkillChangeRequest[];
  complete: boolean;
  loaded: boolean;
  isFetching: boolean;
  error: Error | null;
  incomplete: boolean;
};

type FiltersProps = {
  values: { status: string | null; proposedBy: string[] };
  optionsById: Record<string, { value: string; label: string }[]>;
  showClearAll?: boolean;
};

const testState = vi.hoisted(() => ({
  values: { status: null as string | null, proposedBy: [] as string[] },
  lists: {} as Record<string, Partial<ListState>>,
  requested: [] as string[],
  suggestion: undefined as Record<string, unknown> | undefined,
  searchValue: "",
  filters: undefined as FiltersProps | undefined,
  refetch: vi.fn<() => void>(),
  loadMore: vi.fn<() => void>(),
  refetchMembers: vi.fn<() => Promise<void>>(),
}));

vi.mock("@/components/filters", () => ({
  defineFilters: <T,>(value: T) => value,
  useFilterState: () => ({
    values: testState.values,
    setValue: vi.fn(),
    clearValue: vi.fn(),
    clearAll: vi.fn(),
  }),
}));
// The toolbar is the shared one; these stand-ins expose what the list hands
// it and let a test drive the search box.
vi.mock("@/components/page-layout", () => {
  const Toolbar = Object.assign(
    ({ children }: { children: ReactNode }) => <div>{children}</div>,
    {
      Search: ({ onChange }: { onChange: (value: string) => void }) => (
        <button onClick={() => onChange(testState.searchValue)}>
          Apply search
        </button>
      ),
      Filters: (props: FiltersProps) => {
        testState.filters = props;
        return null;
      },
      Refresh: ({ onRefresh }: { onRefresh: () => void }) => (
        <button onClick={onRefresh}>Refresh</button>
      ),
    },
  );
  return { Page: { Toolbar } };
});
vi.mock("@/routes", () => ({
  useRoutes: () => ({
    skills: {
      detail: {
        changes: {
          change: {
            href: (skillId: string, changeId: string) =>
              `/skills/${skillId}/changes/${changeId}`,
          },
        },
      },
    },
  }),
}));
vi.mock("./SkillDetailContext", () => ({
  useSkillDetailContext: () => ({
    skillQueryData: { skill: { id: "skill_a" }, latestVersion: current },
  }),
}));
vi.mock("./use-skill-change-requests", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./use-skill-change-requests")>()),
  useSkillChangeRequestList: (_skillId: string, status: string) => {
    testState.requested.push(status);
    return {
      changeRequests: [],
      complete: true,
      loaded: true,
      isFetching: false,
      error: null,
      incomplete: false,
      refetch: testState.refetch,
      loadMore: testState.loadMore,
      ...testState.lists[status],
    };
  },
}));
vi.mock("./use-skill-suggestion", () => ({
  useSkillSuggestionReview: () => ({ suggestion: testState.suggestion }),
}));
vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({
    data: {
      members: [
        { id: "user_amara", name: "Amara Okafor", email: "amara@example.com" },
        { id: "user_lucas", name: "", email: "lucas@example.com" },
      ],
    },
    refetch: testState.refetchMembers,
  }),
}));
vi.mock("./SkillChangeDetail", () => ({
  default: () => <div data-testid="detail" />,
}));

function file(path: string, sha256: string) {
  return {
    path,
    sha256,
    sizeBytes: 10,
    contentType: "text/plain",
    executable: path.startsWith("scripts/"),
  };
}

const current = {
  id: "version_current",
  content: "old",
  files: [file("scripts/check.sh", "1"), file("notes.md", "2")],
};

function changeRequest(
  overrides: Partial<SkillChangeRequest>,
): SkillChangeRequest {
  return {
    id: "cr_1",
    title: "Add a rollback step",
    description: "Nobody knew when to roll back.",
    status: "open",
    outOfDate: false,
    content: "old",
    files: current.files,
    createdByUserId: "user_lucas",
    createdAt: new Date("2026-12-08T10:00:00Z"),
    updatedAt: new Date("2026-12-08T10:00:00Z"),
    ...overrides,
  } as unknown as SkillChangeRequest;
}

const rollback = changeRequest({ content: "new" });
const failover = changeRequest({
  id: "cr_2",
  title: "Fail over automatically",
  description: "The health check already knows when it is safe.",
  outOfDate: true,
  files: [file("scripts/check.sh", "9"), file("notes.md", "2")],
  createdByUserId: "user_amara",
  updatedAt: new Date("2026-12-09T10:00:00Z"),
});

function Location(): JSX.Element {
  return <output data-testid="location">{useLocation().pathname}</output>;
}

function render(): void {
  renderRaw(
    <MemoryRouter>
      <TooltipProvider>
        <SkillChanges />
        <Location />
      </TooltipProvider>
    </MemoryRouter>,
  );
}

/** The table's data rows, each as the text of its cells. */
function rows(): string[][] {
  return screen
    .getAllByRole("row")
    .slice(1)
    .map((row) =>
      within(row)
        .getAllByRole("cell")
        .map((cell) => cell.textContent ?? ""),
    );
}

afterEach(() => {
  cleanup();
  testState.values = { status: null, proposedBy: [] };
  testState.lists = {};
  testState.requested = [];
  testState.suggestion = undefined;
  testState.searchValue = "";
  testState.filters = undefined;
  testState.refetch.mockReset();
  testState.loadMore.mockReset();
  testState.refetchMembers.mockReset();
});

describe("SkillChanges route", () => {
  // The detail route in routes.tsx names its param `:changeRequestId`.
  it("opens the review when the URL names a change request", () => {
    renderRaw(
      <MemoryRouter initialEntries={["/skills/skill_a/changes/cr_1"]}>
        <TooltipProvider>
          <Routes>
            <Route
              path="/skills/:skillId/changes/:changeRequestId"
              element={<SkillChanges />}
            />
          </Routes>
        </TooltipProvider>
      </MemoryRouter>,
    );

    expect(screen.getByTestId("detail")).toBeTruthy();
    expect(screen.queryByRole("table")).toBeNull();
  });
});

describe("SkillChanges list", () => {
  it("lists open change requests, newest first, with what a reviewer scans for", () => {
    testState.lists.open = { changeRequests: [rollback, failover] };
    render();

    expect(
      screen.getAllByRole("columnheader").map((header) => header.textContent),
    ).toEqual(["Change", "Status", "Proposed by", "Files", "Updated", ""]);
    const [first, second] = rows();
    // The stale one changes a script; the other changes only SKILL.md.
    expect(first?.slice(0, 4)).toEqual([
      "Fail over automaticallyThe health check already knows when it is safe.",
      "OpenStale",
      "Amara Okafor",
      "1 changedScripts",
    ]);
    expect(second?.slice(0, 4)).toEqual([
      "Add a rollback stepNobody knew when to roll back.",
      "Open",
      // No name on record, so the address stands in.
      "lucas@example.com",
      "1 changed",
    ]);
    expect(
      screen
        .getByRole("link", { name: "Add a rollback step" })
        .getAttribute("href"),
    ).toBe("/skills/skill_a/changes/cr_1");
  });

  it("opens on the open ones, and offers no reset until the reader moves off them", () => {
    render();
    expect(testState.requested).toContain("open");
    expect(testState.requested).not.toContain("merged");
    expect(testState.filters?.values.status).toBe("open");
    expect(testState.filters?.showClearAll).toBe(false);
    expect(testState.filters?.optionsById.status?.map((o) => o.label)).toEqual([
      "Open",
      "Merged",
      "Closed",
    ]);
  });

  it("lists the status the URL asks for", () => {
    testState.values = { status: "merged", proposedBy: [] };
    testState.lists.merged = {
      changeRequests: [changeRequest({ status: "merged", files: [] })],
    };
    render();
    expect(testState.requested).toContain("merged");
    expect(testState.filters?.values.status).toBe("merged");
    expect(testState.filters?.showClearAll).toBe(true);
    // A merged change keeps no files of its own, so there is no count.
    expect(rows()[0]?.slice(1, 4)).toEqual([
      "Merged",
      "lucas@example.com",
      "-",
    ]);
  });

  it("treats an unknown status in the URL as open", () => {
    testState.values = { status: "everything", proposedBy: [] };
    render();
    expect(testState.requested).toEqual(expect.arrayContaining(["open"]));
    expect(testState.requested).not.toContain("everything");
  });

  it("puts the suggested edit among the open changes only", () => {
    testState.suggestion = {
      status: "open",
      rationale: "Agents kept asking who to page.",
      updatedAt: new Date("2026-12-10T10:00:00Z"),
    };
    testState.lists.open = { changeRequests: [rollback] };
    render();
    expect(rows()[0]?.slice(0, 4)).toEqual([
      "Suggested editAgents kept asking who to page.",
      "Open",
      "Agent feedback",
      "-",
    ]);
    expect(
      screen.getByRole("link", { name: "Suggested edit" }).getAttribute("href"),
    ).toBe("/skills/skill_a/changes/suggestion");
    cleanup();

    testState.values = { status: "closed", proposedBy: [] };
    testState.lists.closed = {
      changeRequests: [changeRequest({ status: "closed" })],
    };
    render();
    expect(screen.queryByText("Suggested edit")).toBeNull();
  });

  it("narrows to the people picked, from those who proposed something", () => {
    testState.suggestion = {
      status: "open",
      rationale: "Agents kept asking who to page.",
      updatedAt: new Date("2026-12-10T10:00:00Z"),
    };
    testState.lists.open = { changeRequests: [rollback, failover] };
    testState.values = { status: null, proposedBy: ["user_amara"] };
    render();
    expect(rows().map((row) => row[2])).toEqual(["Amara Okafor"]);
    expect(testState.filters?.optionsById.proposedBy).toEqual([
      { value: "user_amara", label: "Amara Okafor" },
      { value: "user_lucas", label: "lucas@example.com" },
    ]);
    expect(testState.filters?.showClearAll).toBe(true);
  });

  it("searches titles, descriptions and proposers", () => {
    testState.lists.open = { changeRequests: [rollback, failover] };
    render();
    testState.searchValue = "  ROLL back";
    fireEvent.click(screen.getByRole("button", { name: "Apply search" }));
    expect(rows().map((row) => row[2])).toEqual(["lucas@example.com"]);

    testState.searchValue = "amara";
    fireEvent.click(screen.getByRole("button", { name: "Apply search" }));
    expect(rows().map((row) => row[2])).toEqual(["Amara Okafor"]);

    testState.searchValue = "nothing like this";
    fireEvent.click(screen.getByRole("button", { name: "Apply search" }));
    expect(
      screen.getByText("No change requests match these filters."),
    ).toBeTruthy();
  });

  it("sorts by a column when its header is picked", () => {
    testState.lists.open = { changeRequests: [rollback, failover] };
    render();
    fireEvent.click(screen.getByRole("button", { name: /Change/ }));
    expect(rows().map((row) => row[2])).toEqual([
      "lucas@example.com",
      "Amara Okafor",
    ]);
  });

  it("opens a change when its row is picked", () => {
    testState.lists.open = { changeRequests: [rollback] };
    render();
    fireEvent.click(screen.getAllByRole("row")[1]!);
    expect(screen.getByTestId("location").textContent).toBe(
      "/skills/skill_a/changes/cr_1",
    );
  });

  it("explains how to propose a change when nothing is open", () => {
    render();
    expect(screen.getByText("No open change requests")).toBeTruthy();
    expect(screen.queryByRole("table")).toBeNull();
    // The toolbar stays, so the merged and closed ones can still be reached.
    expect(screen.getByRole("button", { name: "Refresh" })).toBeTruthy();
  });

  it("says plainly when another status holds nothing", () => {
    testState.values = { status: "merged", proposedBy: [] };
    render();
    expect(screen.getByText("No merged change requests.")).toBeTruthy();
    expect(screen.queryByText("No open change requests")).toBeNull();
  });

  it("shows a placeholder while loading, and the error when loading fails", () => {
    testState.lists.open = { loaded: false, complete: false };
    render();
    // The placeholder is a table of its own, with no headings and no links.
    expect(screen.queryByRole("columnheader", { name: /Change/ })).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.queryByText("No open change requests")).toBeNull();
    cleanup();

    testState.lists.open = { error: new Error("no connection") };
    render();
    expect(screen.getByText("Unable to load change requests")).toBeTruthy();
    expect(screen.getByText("no connection")).toBeTruthy();
  });

  it("says when later pages are still loading, or failed, and retries", () => {
    testState.lists.open = { changeRequests: [rollback], complete: false };
    render();
    expect(
      screen.getByText("Loading all open change requests..."),
    ).toBeTruthy();
    cleanup();

    testState.lists.open = {
      changeRequests: [rollback],
      complete: false,
      incomplete: true,
    };
    render();
    expect(screen.getByText(/this list is\s+cut short/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(testState.loadMore).toHaveBeenCalledTimes(1);
  });

  it("reloads the list on refresh", () => {
    render();
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    expect(testState.refetch).toHaveBeenCalledTimes(1);
  });
});
