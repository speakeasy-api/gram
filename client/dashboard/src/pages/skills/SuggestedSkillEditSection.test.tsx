import type { SkillEditSuggestion } from "@gram/client/models/components/skilleditsuggestion.js";
import type { SkillEditSuggestionChange } from "@gram/client/models/components/skilleditsuggestionchange.js";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SuggestedSkillEditSection } from "./SuggestedSkillEditSection";

const testState = vi.hoisted(() => ({
  suggestion: undefined as SkillEditSuggestion | undefined,
  approve: vi.fn<(changeIds?: string[]) => Promise<void>>(),
  hide: vi.fn<() => void>(),
  manifestDialogProps: null as null | {
    open: boolean;
    supportingFileChanges?: SkillEditSuggestionChange[];
    onSuggestionApproved?: (outcome: string) => void;
  },
}));

vi.mock("@/contexts/Auth", () => ({ useProject: () => ({ id: "project_a" }) }));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: React.ReactNode }) => children,
}));
vi.mock("@gram/client/react-query/skillSuggestionFeedback.js", () => ({
  useSkillSuggestionFeedback: () => ({
    isPending: false,
    error: null,
    data: undefined,
  }),
}));
vi.mock("./use-skill-suggestion", () => ({
  useSkillSuggestionReview: () => ({
    suggestion: testState.suggestion,
    isPending: false,
    loadError: null,
    actionError: null,
    uncertain: false,
    actionsDisabled: false,
    approving: false,
    dismissing: false,
    approve: testState.approve,
    dismiss: vi.fn(),
    refresh: vi.fn(),
    retry: vi.fn(),
    hide: testState.hide,
  }),
}));
// The real diffs load a highlighter; these stand-ins render what the
// reviewer reads so the test can find it.
vi.mock("./SkillTextDiff", () => ({
  default: ({ newLabel }: { newLabel: string }) => <div>{newLabel}</div>,
  SkillPatchDiff: ({ patch }: { patch: string }) => <pre>{patch}</pre>,
}));
vi.mock("./SkillManifestDialog", () => ({
  SkillManifestDialog: (props: {
    open: boolean;
    supportingFileChanges?: SkillEditSuggestionChange[];
    onSuggestionApproved?: (outcome: string) => void;
  }) => {
    testState.manifestDialogProps = props;
    return null;
  },
}));

const CURRENT = "---\nname: runbook\n---\n\nClose the window.\n";
const PROPOSED =
  "---\nname: runbook\n---\n\nClose the window and record the duration.\n";

function change(
  id: string,
  path: string,
  proposedDiff: string,
): SkillEditSuggestionChange {
  return {
    id,
    suggestionId: "suggestion_a",
    proposedDiff,
    rationale: `Rationale for ${id}.`,
    appliesCleanly: true,
    feedbackCount: 0,
    feedbackSessionCount: 0,
    createdAt: new Date("2026-07-01T00:00:00Z"),
    path,
  };
}

const manifestChange = change(
  "manifest",
  "SKILL.md",
  "--- a/SKILL.md\n+++ b/SKILL.md\n@@ -5 +5 @@\n-Close the window.\n+Close the window and record the duration.\n",
);
const rollbackChange = change(
  "rollback",
  "references/rollback.md",
  "--- a/references/rollback.md\n+++ b/references/rollback.md\n@@ -1 +1 @@\n-Notify the channel.\n+Notify the channel and the on-call.\n",
);
const guideChange = change(
  "guide",
  "references/guide.md",
  "--- a/references/guide.md\n+++ b/references/guide.md\n@@ -1 +1 @@\n-Old step.\n+New step.\n",
);

function suggestion(
  changes: SkillEditSuggestionChange[],
  proposedContent: string,
): SkillEditSuggestion {
  return {
    id: "suggestion_a",
    skillId: "skill_a",
    skillName: "runbook",
    skillDisplayName: "Runbook",
    baseVersionId: "version_a",
    changes,
    proposedContent,
    appliesCleanly: true,
    rationale: "r",
    status: "open",
    feedbackCount: 0,
    feedbackSessionCount: 0,
    scoredSessionCount: 0,
    createdAt: new Date("2026-07-01T00:00:00Z"),
    updatedAt: new Date("2026-07-01T00:00:00Z"),
  } as SkillEditSuggestion;
}

const latestVersion = { content: CURRENT } as SkillVersion;

describe("SuggestedSkillEditSection", () => {
  afterEach(cleanup);
  beforeEach(() => {
    testState.approve.mockReset().mockResolvedValue(undefined);
    testState.hide.mockReset();
    testState.manifestDialogProps = null;
  });

  it("shows changes to other files by path and counts them in the selection", async () => {
    testState.suggestion = suggestion(
      [manifestChange, rollbackChange, guideChange],
      PROPOSED,
    );
    render(
      <SuggestedSkillEditSection
        skillId="skill_a"
        latestVersion={latestVersion}
      />,
    );

    const rollback = await screen.findByRole("region", {
      name: "references/rollback.md",
    });
    expect(
      await within(rollback).findByText(/Notify the channel and the on-call/),
    ).toBeTruthy();
    expect(
      screen.getByRole("region", { name: "references/guide.md" }),
    ).toBeTruthy();
    expect(screen.getByText("0 of 3 changes selected")).toBeTruthy();

    fireEvent.click(
      within(rollback).getByRole("checkbox", {
        name: "Select change 1 to references/rollback.md to apply as a batch",
      }),
    );
    expect(screen.getByText("1 of 3 changes selected")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Apply selected (1)" }));

    expect(testState.approve).toHaveBeenCalledWith(["rollback"]);
  });

  it("lets a suggestion that only changes a reference be applied", async () => {
    testState.suggestion = suggestion([rollbackChange], CURRENT);
    render(
      <SuggestedSkillEditSection
        skillId="skill_a"
        latestVersion={latestVersion}
      />,
    );

    const rollback = await screen.findByRole("region", {
      name: "references/rollback.md",
    });
    expect(screen.queryByText("Proposed SKILL.md")).toBeNull();
    fireEvent.click(
      within(rollback).getByRole("button", { name: "Suggested change" }),
    );
    expect(within(rollback).getByText("Rationale for rollback.")).toBeTruthy();
    fireEvent.click(within(rollback).getByRole("button", { name: "Apply" }));

    expect(testState.approve).toHaveBeenCalledWith(["rollback"]);
  });

  it("shows every change, SKILL.md and files, before applying all", async () => {
    testState.suggestion = suggestion(
      [manifestChange, rollbackChange],
      PROPOSED,
    );
    render(
      <SuggestedSkillEditSection
        skillId="skill_a"
        latestVersion={latestVersion}
      />,
    );

    fireEvent.click(await screen.findByRole("button", { name: "Apply all" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Apply all changes",
    });
    expect(
      within(dialog).getByText(/proposes 2 changes to Runbook/),
    ).toBeTruthy();
    expect(await within(dialog).findByText("Proposed SKILL.md")).toBeTruthy();
    expect(
      within(dialog).getByRole("region", { name: "references/rollback.md" }),
    ).toBeTruthy();

    fireEvent.click(
      within(dialog).getByRole("button", { name: "Apply all changes" }),
    );
    expect(testState.approve).toHaveBeenCalledWith();
  });

  it("hands the file changes to the edit dialog so the reviewer can choose", async () => {
    testState.suggestion = suggestion(
      [manifestChange, rollbackChange],
      PROPOSED,
    );
    render(
      <SuggestedSkillEditSection
        skillId="skill_a"
        latestVersion={latestVersion}
      />,
    );

    fireEvent.click(await screen.findByRole("button", { name: "Apply all" }));
    const dialog = await screen.findByRole("dialog", {
      name: "Apply all changes",
    });
    fireEvent.click(
      within(dialog).getByRole("button", { name: "Edit before applying" }),
    );

    expect(testState.manifestDialogProps?.open).toBe(true);
    expect(
      testState.manifestDialogProps?.supportingFileChanges?.map((c) => c.id),
    ).toEqual(["rollback"]);
  });

  it("keeps the suggestion on screen when an edited approval leaves file changes", async () => {
    testState.suggestion = suggestion(
      [manifestChange, rollbackChange],
      PROPOSED,
    );
    render(
      <SuggestedSkillEditSection
        skillId="skill_a"
        latestVersion={latestVersion}
      />,
    );
    await screen.findByRole("region", { name: "references/rollback.md" });

    testState.manifestDialogProps?.onSuggestionApproved?.("partially_applied");
    expect(testState.hide).not.toHaveBeenCalled();

    testState.manifestDialogProps?.onSuggestionApproved?.("applied");
    expect(testState.hide).toHaveBeenCalledTimes(1);
  });
});
