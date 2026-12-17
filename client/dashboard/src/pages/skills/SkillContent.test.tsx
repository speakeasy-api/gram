import { TooltipProvider } from "@/components/ui/Tooltip";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import SkillContent from "./SkillContent";

function makeVersion(id: string, body: string): SkillVersion {
  return {
    id,
    canonicalSha256: `${id}0000000000`,
    content: `---\nname: example\ndescription: Example.\n---\n${body}`,
    createdAt: new Date("2026-01-02T00:00:00Z"),
    files: [],
    frontmatter: {},
    specValid: true,
    validationErrors: [],
  } as unknown as SkillVersion;
}

const current = makeVersion("version_current", "Current manifest body");
const older = makeVersion("version_older", "Older manifest body");

const testState = vi.hoisted(() => ({
  versionParam: null as string | null,
  pages: undefined as SkillVersion[][] | undefined,
  hasNextPage: false,
  isFetching: false,
  isError: false,
  fetchNextPage: vi.fn<(options?: { cancelRefetch?: boolean }) => void>(),
  refetch: vi.fn<(options?: { cancelRefetch?: boolean }) => void>(),
  setParam: vi.fn<(name: string, value: string | null) => void>(),
}));

vi.mock("./SkillDetailContext", () => ({
  useSkillDetailContext: () => ({
    skillQueryData: {
      skill: { id: "skill_a", name: "example" },
      latestVersion: current,
    },
  }),
}));
vi.mock("@gram/client/react-query/skillVersions.js", () => ({
  useSkillVersionsInfinite: () => ({
    data: testState.pages && {
      pages: testState.pages.map((versions) => ({ result: { versions } })),
    },
    // A failed first page leaves no data, and is an error, not pending.
    isPending: !testState.pages && !testState.isError,
    isError: testState.isError,
    isFetching: testState.isFetching,
    isFetchingNextPage: false,
    hasNextPage: testState.hasNextPage,
    fetchNextPage: testState.fetchNextPage,
    refetch: testState.refetch,
  }),
}));
vi.mock("nuqs", () => ({
  useQueryState: (name: string) => [
    name === "version" ? testState.versionParam : null,
    (value: string | null) => testState.setParam(name, value),
  ],
}));
vi.mock("react-router", () => ({
  useParams: () => ({ skillId: "skill_a" }),
}));
vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project_a", slug: "project" }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("@/components/platform-mcp/member-workflow-cta", () => ({
  MemberWorkflowCTA: () => null,
}));
vi.mock("./SkillManifestDialog", () => ({
  SkillManifestDialog: () => null,
}));
vi.mock("./SkillFiles", () => ({
  SkillFileList: () => null,
  SkillFileViewer: () => null,
}));
vi.mock("./SkillVersionPicker", () => ({
  SkillVersionPicker: ({ viewedVersion }: { viewedVersion: SkillVersion }) => (
    <div data-testid="picker">{viewedVersion.id}</div>
  ),
}));
vi.mock("@/elements/components/Markdown", () => ({
  Markdown: ({ children }: { children: string }) => <div>{children}</div>,
}));
vi.mock("@/components/diffs/provider", () => ({
  HighlightProvider: ({ children }: { children: ReactNode }) => (
    <div>{children}</div>
  ),
}));
vi.mock("@pierre/diffs/react", () => ({
  File: () => null,
}));

function content(): JSX.Element {
  return (
    <TooltipProvider>
      <SkillContent />
    </TooltipProvider>
  );
}

beforeEach(() => {
  testState.versionParam = null;
  testState.pages = undefined;
  testState.hasNextPage = false;
  testState.isFetching = false;
  testState.isError = false;
  testState.fetchNextPage.mockReset();
  testState.refetch.mockReset();
  testState.setParam.mockReset();
});
afterEach(cleanup);

describe("SkillContent", () => {
  it("does not show the current version while a linked version is on a page that is not loaded", () => {
    testState.versionParam = older.id;
    testState.pages = [[current]];
    testState.hasNextPage = true;

    const view = render(content());

    expect(
      screen.getByRole("status", { name: "Loading this version" }),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Propose a change" }),
    ).toBeNull();
    expect(screen.queryByText(/Current manifest body/)).toBeNull();
    expect(screen.queryByTestId("picker")).toBeNull();
    // It asks for the next page without cancelling a fetch already running.
    expect(testState.fetchNextPage).toHaveBeenCalledTimes(1);
    expect(testState.fetchNextPage).toHaveBeenCalledWith({
      cancelRefetch: false,
    });

    testState.pages = [[current], [older]];
    testState.hasNextPage = false;
    view.rerender(content());

    expect(screen.getByText(/Older manifest body/)).toBeTruthy();
    expect(screen.getByTestId("picker").textContent).toBe(older.id);
    expect(
      screen.queryByRole("button", { name: "Propose a change" }),
    ).toBeNull();
    expect(testState.fetchNextPage).toHaveBeenCalledTimes(1);
  });

  it("waits for the first page before showing a linked version", () => {
    testState.versionParam = older.id;

    render(content());

    expect(
      screen.getByRole("status", { name: "Loading this version" }),
    ).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Propose a change" }),
    ).toBeNull();
    expect(testState.fetchNextPage).not.toHaveBeenCalled();
  });

  it("says so when the linked version cannot be found", () => {
    testState.versionParam = "version_gone";
    testState.pages = [[current, older]];

    render(content());

    expect(
      screen.getByText(
        "The linked version was not found. Showing the current version.",
      ),
    ).toBeTruthy();
    expect(screen.getByText(/Current manifest body/)).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Propose a change" }),
    ).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(testState.fetchNextPage).not.toHaveBeenCalled();
  });

  it("still treats the version as not found when the whole list is loaded and a refresh fails", () => {
    testState.versionParam = "version_gone";
    testState.pages = [[current, older]];
    testState.isError = true;

    render(content());

    expect(
      screen.getByText(
        "The linked version was not found. Showing the current version.",
      ),
    ).toBeTruthy();
    expect(screen.getByText(/Current manifest body/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });

  it("shows an error with a retry, not the current version, when a page fails", () => {
    testState.versionParam = older.id;
    testState.pages = [[current]];
    testState.hasNextPage = true;
    testState.isError = true;

    const view = render(content());

    expect(screen.getByText("Couldn't load this version")).toBeTruthy();
    // The current version must not stand in for the linked one.
    expect(
      screen.queryByRole("button", { name: "Propose a change" }),
    ).toBeNull();
    expect(screen.queryByText(/Current manifest body/)).toBeNull();
    expect(screen.queryByTestId("picker")).toBeNull();
    expect(screen.queryByText(/Showing the current version/)).toBeNull();
    // It does not keep asking for the failed page on its own.
    expect(testState.fetchNextPage).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    // Only the failed page is asked for again.
    expect(testState.fetchNextPage).toHaveBeenCalledTimes(1);
    expect(testState.fetchNextPage).toHaveBeenCalledWith({
      cancelRefetch: false,
    });
    expect(testState.refetch).not.toHaveBeenCalled();

    testState.isFetching = true;
    view.rerender(content());

    expect(screen.getByRole("button", { name: "Retrying…" })).toHaveProperty(
      "disabled",
      true,
    );

    testState.pages = [[current], [older]];
    testState.hasNextPage = false;
    testState.isFetching = false;
    testState.isError = false;
    view.rerender(content());

    expect(screen.getByText(/Older manifest body/)).toBeTruthy();
    expect(screen.queryByText("Couldn't load this version")).toBeNull();
    expect(
      screen.queryByRole("button", { name: "Propose a change" }),
    ).toBeNull();
  });

  it("reloads the list when the first page fails", () => {
    testState.versionParam = older.id;
    testState.isError = true;

    render(content());

    expect(screen.getByText("Couldn't load this version")).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Propose a change" }),
    ).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    expect(testState.refetch).toHaveBeenCalledTimes(1);
    expect(testState.fetchNextPage).not.toHaveBeenCalled();
  });

  it("offers the current version as a way out of a failed lookup", () => {
    testState.versionParam = older.id;
    testState.pages = [[current]];
    testState.hasNextPage = true;
    testState.isError = true;

    render(content());
    fireEvent.click(
      screen.getByRole("button", { name: "Show current version" }),
    );

    expect(testState.setParam).toHaveBeenCalledWith("version", null);
    expect(testState.setParam).toHaveBeenCalledWith("file", null);
  });

  it("shows the current version with its propose action when no version is linked", () => {
    testState.pages = [[current, older]];

    render(content());

    expect(screen.getByText(/Current manifest body/)).toBeTruthy();
    expect(
      screen.getByRole("button", { name: "Propose a change" }),
    ).toBeTruthy();
    expect(screen.queryByText(/could not be loaded/)).toBeNull();
  });
});
