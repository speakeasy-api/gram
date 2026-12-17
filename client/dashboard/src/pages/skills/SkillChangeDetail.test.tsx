import {
  cleanup,
  fireEvent,
  render as renderRaw,
  screen,
} from "@testing-library/react";
import { MemoryRouter, Route, Routes } from "react-router";
import { afterEach, describe, expect, it, vi } from "vitest";
import SkillChangeDetail from "./SkillChangeDetail";

type Lookup = {
  changeRequest: Record<string, unknown> | undefined;
  loaded: boolean;
  error: Error | null;
};

const testState = vi.hoisted(() => ({
  lookup: { changeRequest: undefined, loaded: true, error: null } as Lookup,
  lookedUp: [] as (string | undefined)[],
  wantedVersions: [] as (string | undefined)[][],
  versions: new Map<string, { id: string }>(),
  versionsLoaded: true,
  suggestion: undefined as Record<string, unknown> | undefined,
  suggestionPending: false,
  suggestionError: null as Error | null,
  retrySuggestion: vi.fn<() => void>(),
  panel: undefined as Record<string, unknown> | undefined,
}));

vi.mock("@/routes", () => ({
  useRoutes: () => ({
    skills: { detail: { changes: { href: () => "/changes" } } },
  }),
}));
vi.mock("./SkillDetailContext", () => ({
  useSkillDetailContext: () => ({
    skillQueryData: {
      skill: { id: "skill_a" },
      latestVersion: { id: "version_current" },
    },
  }),
}));
vi.mock("./use-skill-change-requests", () => ({
  SUGGESTION_CHANGE_ID: "suggestion",
  useSkillChangeRequest: (_skillId: string, id: string | undefined) => {
    testState.lookedUp.push(id);
    return testState.lookup;
  },
  useSkillVersionsById: (_skillId: string, ids: (string | undefined)[]) => {
    testState.wantedVersions.push(ids);
    return {
      versions: testState.versions,
      loaded: testState.versionsLoaded,
      error: null,
    };
  },
}));
vi.mock("./use-skill-suggestion", () => ({
  useSkillSuggestionReview: () => ({
    suggestion: testState.suggestion,
    isPending: testState.suggestionPending,
    loadError: testState.suggestionError,
    retry: testState.retrySuggestion,
  }),
}));
vi.mock("./SkillChangeRequests", () => ({
  SkillChangeRequestPanel: (props: Record<string, unknown>) => {
    testState.panel = props;
    return <div data-testid="panel" />;
  },
}));
vi.mock("./SuggestedSkillEditSection", () => ({
  SuggestedSkillEditSection: () => <div data-testid="suggestion" />,
}));

function render(changeId: string): void {
  renderRaw(
    <MemoryRouter initialEntries={[`/changes/${changeId}`]}>
      <Routes>
        <Route
          path="/changes/:changeRequestId"
          element={<SkillChangeDetail />}
        />
      </Routes>
    </MemoryRouter>,
  );
}

afterEach(() => {
  cleanup();
  testState.lookup = { changeRequest: undefined, loaded: true, error: null };
  testState.lookedUp = [];
  testState.wantedVersions = [];
  testState.versions = new Map();
  testState.versionsLoaded = true;
  testState.suggestion = undefined;
  testState.suggestionPending = false;
  testState.suggestionError = null;
  testState.retrySuggestion.mockReset();
  testState.panel = undefined;
});

describe("SkillChangeDetail", () => {
  it("reviews an open change request against the current version", () => {
    testState.lookup.changeRequest = { id: "cr_1", status: "open" };
    render("cr_1");
    expect(screen.getByTestId("panel")).toBeTruthy();
    expect(testState.lookedUp).toContain("cr_1");
    expect(testState.panel).toMatchObject({
      skillId: "skill_a",
      current: { id: "version_current" },
      base: undefined,
      mergedVersion: undefined,
    });
    // Nothing else is needed to review it, so no version is looked up.
    expect(testState.wantedVersions.at(-1)).toEqual([]);
    expect(
      screen.getByRole("link", { name: "All change requests" }),
    ).toBeTruthy();
  });

  it("hands a merged one the versions it was merged between", () => {
    testState.lookup.changeRequest = {
      id: "cr_1",
      status: "merged",
      baseVersionId: "v1",
      mergedVersionId: "v2",
    };
    testState.versions = new Map([
      ["v1", { id: "v1" }],
      ["v2", { id: "v2" }],
    ]);
    render("cr_1");
    expect(testState.wantedVersions.at(-1)).toEqual(["v1", "v2"]);
    expect(testState.panel).toMatchObject({
      base: { id: "v1" },
      mergedVersion: { id: "v2" },
      versionsLoaded: true,
    });
  });

  it("shows the suggested edit under its own id", () => {
    testState.suggestion = { id: "suggestion_1" };
    render("suggestion");
    expect(screen.getByTestId("suggestion")).toBeTruthy();
    // The id names no change request, so none is looked up.
    expect(testState.lookedUp.at(-1)).toBeUndefined();
  });

  it("says when the suggested edit is gone", () => {
    render("suggestion");
    expect(
      screen.getByText("This suggested edit is no longer open"),
    ).toBeTruthy();
  });

  it("offers a retry, not a resolved message, when the suggested edit fails to load", () => {
    testState.suggestionError = new Error("network down");
    render("suggestion");
    expect(screen.getByText("Unable to load the suggested edit")).toBeTruthy();
    expect(
      screen.queryByText("This suggested edit is no longer open"),
    ).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(testState.retrySuggestion).toHaveBeenCalledTimes(1);
  });

  it("waits while the change request is being looked up", () => {
    testState.lookup.loaded = false;
    render("cr_1");
    expect(screen.queryByTestId("panel")).toBeNull();
    expect(
      screen.queryByText("This change request could not be found"),
    ).toBeNull();
  });

  it("says when no change request has that id", () => {
    render("cr_missing");
    expect(
      screen.getByText("This change request could not be found"),
    ).toBeTruthy();
  });

  it("shows why the change could not be loaded", () => {
    testState.lookup.error = new Error("no connection");
    render("cr_1");
    expect(screen.getByText("Unable to load this change")).toBeTruthy();
    expect(screen.getByText("no connection")).toBeTruthy();
  });
});
