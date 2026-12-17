import type { ApproveSkillSuggestionResultOutcome } from "@gram/client/models/components/approveskillsuggestionresult.js";
import type { SkillEditSuggestionChange } from "@gram/client/models/components/skilleditsuggestionchange.js";
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { strToU8, zipSync } from "fflate";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SkillManifestDialog } from "./SkillManifestDialog";
import {
  MAX_SKILL_MANIFEST_BYTES,
  SKILL_MANIFEST_TEMPLATE,
} from "./skill-manifest";

const testState = vi.hoisted(() => ({
  queryClient: { id: "query-client", fetchQuery: vi.fn() },
  create: {
    mutateAsync: vi.fn(),
    reset: vi.fn(),
    isPending: false,
  },
  approveSuggestion: {
    mutateAsync: vi.fn(),
    reset: vi.fn(),
    isPending: false,
  },
  createChangeRequest: {
    mutateAsync: vi.fn(),
    reset: vi.fn(),
    isPending: false,
  },
  updateChangeRequest: {
    mutateAsync: vi.fn(),
    reset: vi.fn(),
    isPending: false,
  },
  invalidateSkills: vi.fn().mockResolvedValue(undefined),
  invalidateSkill: vi.fn().mockResolvedValue(undefined),
  invalidateDistributions: vi.fn().mockResolvedValue(undefined),
  invalidateVersions: vi.fn().mockResolvedValue(undefined),
  invalidateSuggestions: vi.fn().mockResolvedValue(undefined),
  invalidateFeedback: vi.fn().mockResolvedValue(undefined),
  invalidateEfficacy: vi.fn().mockResolvedValue(undefined),
  setSkillParam: vi.fn(),
}));

vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => testState.queryClient,
}));
vi.mock("@gram/client/react-query/createSkill.js", () => ({
  useCreateSkillMutation: () => testState.create,
}));
vi.mock("@gram/client/react-query/approveSkillSuggestion.js", () => ({
  useApproveSkillSuggestionMutation: () => testState.approveSuggestion,
}));
vi.mock("@gram/client/react-query/createSkillChangeRequest.js", () => ({
  useCreateSkillChangeRequestMutation: () => testState.createChangeRequest,
}));
vi.mock("@gram/client/react-query/updateSkillChangeRequest.js", () => ({
  useUpdateSkillChangeRequestMutation: () => testState.updateChangeRequest,
}));
vi.mock("@gram/client/react-query/skillChangeRequests.js", () => ({
  invalidateAllSkillChangeRequests: vi.fn().mockResolvedValue(undefined),
}));
vi.mock("@gram/client/react-query/skillChangeRequestFile.core.js", () => ({
  buildSkillChangeRequestFileQuery: (
    _client: unknown,
    request: { changeRequestId: string; path: string },
  ) => ({ queryKey: ["change-request-file", request] }),
}));
vi.mock("@gram/client/react-query/skills.js", () => ({
  invalidateAllSkills: testState.invalidateSkills,
}));
vi.mock("@gram/client/react-query/skill.js", () => ({
  invalidateAllSkill: testState.invalidateSkill,
}));
vi.mock("@gram/client/react-query/skillDistributions.js", () => ({
  invalidateAllSkillDistributions: testState.invalidateDistributions,
}));
vi.mock("@gram/client/react-query/skillVersions.js", () => ({
  invalidateAllSkillVersions: testState.invalidateVersions,
}));
vi.mock("@gram/client/react-query/skillSuggestions.js", () => ({
  invalidateAllSkillSuggestions: testState.invalidateSuggestions,
}));
vi.mock("@gram/client/react-query/skillFeedback.js", () => ({
  invalidateAllSkillFeedback: testState.invalidateFeedback,
}));
vi.mock("@gram/client/react-query/skillEfficacyInsights.js", () => ({
  invalidateAllSkillEfficacyInsights: testState.invalidateEfficacy,
}));
vi.mock("@gram/client/react-query/skillTags.js", () => ({
  invalidateAllSkillTags: vi.fn().mockResolvedValue(undefined),
}));
vi.mock("@gram/client/react-query/_context.js", () => ({
  useGramContext: () => ({ id: "gram-client" }),
}));
vi.mock("nuqs", () => ({
  useQueryState: () => [null, testState.setSkillParam],
}));

const VALID_MANIFEST =
  "---\nname: example\ndescription: Example skill.\n---\n# Example";
const UPDATED_MANIFEST =
  "---\nname: example\ndescription: Updated example skill.\n---\n# Updated";
const INVALID_MANIFEST =
  "---\nname: Example\ndescription: Example skill.\n---\n# Example";

const validResult = {
  createdSkill: true,
  createdVersion: true,
  skill: { id: "skill_result" },
  version: {
    id: "version_result",
    content: VALID_MANIFEST,
    description: "Example skill.",
    specValid: true,
    validationErrors: [],
  },
};

function suggestedFileChange(
  id: string,
  path: string,
): SkillEditSuggestionChange {
  return {
    id,
    suggestionId: "suggestion_a",
    proposedDiff: `--- a/${path}\n+++ b/${path}\n@@ -1 +1 @@\n-a\n+b\n`,
    rationale: `Rationale for ${id}.`,
    appliesCleanly: true,
    feedbackCount: 0,
    feedbackSessionCount: 0,
    createdAt: new Date("2026-07-01T00:00:00Z"),
    path,
  };
}

function ApprovalHarness(): JSX.Element {
  const [open, setOpen] = useState(true);
  return (
    <>
      <button onClick={() => setOpen(true)}>Reopen approval</button>
      <SkillManifestDialog
        mode="approve-suggestion"
        open={open}
        onOpenChange={setOpen}
        suggestionId="suggestion_a"
        initialContent={UPDATED_MANIFEST}
      />
    </>
  );
}

beforeEach(() => {
  testState.create.isPending = false;
  testState.create.mutateAsync.mockReset();
  testState.create.reset.mockReset();
  testState.approveSuggestion.isPending = false;
  testState.createChangeRequest.mutateAsync.mockReset();
  testState.updateChangeRequest.mutateAsync.mockReset();
  testState.approveSuggestion.mutateAsync.mockReset();
  testState.approveSuggestion.reset.mockReset();
  testState.invalidateSkills.mockReset().mockResolvedValue(undefined);
  testState.invalidateSkill.mockReset().mockResolvedValue(undefined);
  testState.invalidateDistributions.mockReset().mockResolvedValue(undefined);
  testState.invalidateVersions.mockReset().mockResolvedValue(undefined);
  testState.invalidateSuggestions.mockReset().mockResolvedValue(undefined);
  testState.invalidateFeedback.mockReset().mockResolvedValue(undefined);
  testState.invalidateEfficacy.mockReset().mockResolvedValue(undefined);
  testState.setSkillParam.mockReset();
  testState.queryClient.fetchQuery.mockReset();
});

const existingFiles = [
  {
    path: "references/REFERENCE.md",
    sha256: "a".repeat(64),
    sizeBytes: 5,
    contentType: "text/markdown; charset=utf-8",
  },
  {
    path: "scripts/run.sh",
    sha256: "b".repeat(64),
    sizeBytes: 9,
    contentType: "text/x-shellscript; charset=utf-8",
  },
];

function zipFile(entries: Record<string, string>, name = "skill.zip"): File {
  const zip = zipSync(
    Object.fromEntries(
      Object.entries(entries).map(([path, text]) => [path, strToU8(text)]),
    ),
  );
  return new File([zip], name, { type: "application/zip" });
}

/** A zip whose bytes arrive only when `finish` is called. */
async function deferredZip(
  entries: Record<string, string>,
): Promise<{ file: File; finish: () => Promise<void> }> {
  const file = zipFile(entries);
  const bytes = await file.arrayBuffer();
  let release: () => void = () => {};
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  vi.spyOn(file, "arrayBuffer").mockImplementation(async () => {
    await gate;
    return bytes;
  });
  return {
    file,
    finish: () =>
      act(async () => {
        release();
        await new Promise<void>((resolve) => {
          setTimeout(resolve, 0);
        });
      }),
  };
}

function lastProposalBody(): Record<string, unknown> {
  const call = testState.createChangeRequest.mutateAsync.mock.calls.at(
    -1,
  )?.[0] as {
    request: { createSkillChangeRequestRequestBody: Record<string, unknown> };
  };
  return call.request.createSkillChangeRequestRequestBody;
}

/** Fills the title a proposal needs, then submits it. */
function proposeChange(): void {
  fireEvent.change(screen.getByLabelText("Title"), {
    target: { value: "Change" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Propose change" }));
}

afterEach(cleanup);

describe("SkillManifestDialog", () => {
  it("uses the exact create wrapper and broadly invalidates before navigating by result skill ID", async () => {
    testState.create.mutateAsync.mockResolvedValue(validResult);
    render(<SkillManifestDialog mode="create" open onOpenChange={() => {}} />);
    fireEvent.change(screen.getByLabelText("SKILL.md content"), {
      target: { value: VALID_MANIFEST },
    });
    fireEvent.click(screen.getByRole("button", { name: "Add skill" }));

    await waitFor(() => {
      expect(testState.create.mutateAsync).toHaveBeenCalledWith({
        request: {
          createSkillRequestBody: {
            content: VALID_MANIFEST,
          },
        },
      });
    });
    expect(testState.invalidateSkills).toHaveBeenCalledWith(
      testState.queryClient,
    );
    expect(testState.invalidateSkill).toHaveBeenCalledWith(
      testState.queryClient,
    );
    expect(testState.invalidateDistributions).toHaveBeenCalledWith(
      testState.queryClient,
    );
    expect(testState.invalidateVersions).toHaveBeenCalledWith(
      testState.queryClient,
    );
    expect(testState.invalidateSuggestions).toHaveBeenCalledWith(
      testState.queryClient,
    );
    expect(testState.invalidateFeedback).toHaveBeenCalledWith(
      testState.queryClient,
    );
    expect(testState.invalidateEfficacy).toHaveBeenCalledWith(
      testState.queryClient,
    );
    await waitFor(() => {
      expect(testState.setSkillParam).toHaveBeenCalledWith("skill_result");
    });
  });

  it("proposes an edit as a change request instead of adding a version", async () => {
    testState.createChangeRequest.mutateAsync.mockResolvedValue({ id: "cr_a" });
    const onOpenChange = vi.fn<(open: boolean) => void>();
    render(
      <SkillManifestDialog
        mode="propose"
        open
        onOpenChange={onOpenChange}
        skillId="skill_a"
        derivedFromVersionId="version_source"
        initialContent={UPDATED_MANIFEST}
      />,
    );

    // A proposal needs a title before anything is sent.
    fireEvent.click(screen.getByRole("button", { name: "Propose change" }));
    expect(
      await screen.findByText("Give the change a short title."),
    ).toBeTruthy();
    expect(testState.createChangeRequest.mutateAsync).not.toHaveBeenCalled();

    fireEvent.change(screen.getByLabelText("Title"), {
      target: { value: "  Clarify the steps  " },
    });
    fireEvent.click(screen.getByRole("button", { name: "Propose change" }));

    await waitFor(() => {
      expect(testState.createChangeRequest.mutateAsync).toHaveBeenCalledWith({
        request: {
          createSkillChangeRequestRequestBody: {
            id: "skill_a",
            title: "Clarify the steps",
            description: undefined,
            content: UPDATED_MANIFEST,
            files: undefined,
            baseVersionId: "version_source",
          },
        },
      });
    });
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
  });

  it("saves an edited proposal to the revision it opened and keeps its base", async () => {
    testState.updateChangeRequest.mutateAsync.mockResolvedValue({ id: "cr_a" });
    render(
      <SkillManifestDialog
        mode="edit-proposal"
        open
        onOpenChange={() => {}}
        skillId="skill_a"
        changeRequest={{ id: "cr_a", title: "Clarify the steps", revision: 3 }}
        derivedFromVersionId="version_current"
        initialContent={UPDATED_MANIFEST}
      />,
    );
    expect(screen.getByLabelText<HTMLInputElement>("Title").value).toBe(
      "Clarify the steps",
    );
    // A current proposal has nothing to mark.
    expect(
      screen.queryByText("Mark as written against the current version"),
    ).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save change" }));

    await waitFor(() => {
      expect(testState.updateChangeRequest.mutateAsync).toHaveBeenCalledWith({
        request: {
          updateSkillChangeRequestRequestBody: {
            id: "skill_a",
            changeRequestId: "cr_a",
            title: "Clarify the steps",
            description: undefined,
            content: UPDATED_MANIFEST,
            files: undefined,
            revision: 3,
            baseVersionId: undefined,
          },
        },
      });
    });
    expect(testState.createChangeRequest.mutateAsync).not.toHaveBeenCalled();
  });

  it("saves to the revision the editor opened, even after a refetch", async () => {
    testState.updateChangeRequest.mutateAsync.mockResolvedValue({ id: "cr_a" });
    const editorFor = (revision: number) => (
      <SkillManifestDialog
        mode="edit-proposal"
        open
        onOpenChange={() => {}}
        skillId="skill_a"
        changeRequest={{ id: "cr_a", title: "Clarify the steps", revision }}
        derivedFromVersionId="version_current"
        initialContent={UPDATED_MANIFEST}
      />
    );
    const { rerender } = render(editorFor(3));
    // Someone else saved revision 4 while this draft of revision 3 is open.
    rerender(editorFor(4));
    fireEvent.click(screen.getByRole("button", { name: "Save change" }));

    await waitFor(() =>
      expect(testState.updateChangeRequest.mutateAsync).toHaveBeenCalledTimes(
        1,
      ),
    );
    const variables = testState.updateChangeRequest.mutateAsync.mock
      .calls[0]?.[0] as {
      request: { updateSkillChangeRequestRequestBody: { revision: number } };
    };
    expect(variables.request.updateSkillChangeRequestRequestBody.revision).toBe(
      3,
    );
  });

  it("moves an out-of-date proposal to the current version only when asked", async () => {
    testState.updateChangeRequest.mutateAsync.mockResolvedValue({ id: "cr_a" });
    const dialog = (
      <SkillManifestDialog
        mode="edit-proposal"
        open
        onOpenChange={() => {}}
        skillId="skill_a"
        changeRequest={{
          id: "cr_a",
          title: "Clarify the steps",
          revision: 3,
          outOfDate: true,
        }}
        derivedFromVersionId="version_current"
        initialContent={UPDATED_MANIFEST}
      />
    );
    const savedBase = (call: number): unknown => {
      const args = testState.updateChangeRequest.mutateAsync.mock.calls[call];
      if (!args) throw new Error(`no save number ${call}`);
      const variables = args[0] as {
        request: {
          updateSkillChangeRequestRequestBody: { baseVersionId?: string };
        };
      };
      return variables.request.updateSkillChangeRequestRequestBody
        .baseVersionId;
    };

    // Saving a stale proposal as it is keeps it out of date.
    const { unmount } = render(dialog);
    fireEvent.click(screen.getByRole("button", { name: "Save change" }));
    await waitFor(() =>
      expect(testState.updateChangeRequest.mutateAsync).toHaveBeenCalledTimes(
        1,
      ),
    );
    expect(savedBase(0)).toBeUndefined();
    unmount();

    render(dialog);
    fireEvent.click(
      screen.getByRole("checkbox", {
        name: /Mark as written against the current version/,
      }),
    );
    fireEvent.click(screen.getByRole("button", { name: "Save change" }));
    await waitFor(() =>
      expect(testState.updateChangeRequest.mutateAsync).toHaveBeenCalledTimes(
        2,
      ),
    );
    expect(savedBase(1)).toBe("version_current");
  });

  it("submits edited suggestion content through approve instead of add version", async () => {
    const onSuggestionApproved =
      vi.fn<(outcome: ApproveSkillSuggestionResultOutcome) => void>();
    testState.approveSuggestion.mutateAsync.mockResolvedValue({
      outcome: "applied",
    });
    render(
      <SkillManifestDialog
        mode="approve-suggestion"
        open
        onOpenChange={() => {}}
        suggestionId="suggestion_a"
        initialContent={UPDATED_MANIFEST}
        onSuggestionApproved={onSuggestionApproved}
      />,
    );
    expect(
      screen.getByText(/unless the skill changed, in which case/),
    ).toBeTruthy();
    fireEvent.click(
      screen.getByRole("button", { name: "Approve edited suggestion" }),
    );

    await waitFor(() => {
      expect(testState.approveSuggestion.mutateAsync).toHaveBeenCalledWith({
        request: {
          approveSkillSuggestionRequestBody: {
            id: "suggestion_a",
            content: UPDATED_MANIFEST,
          },
        },
      });
    });
    expect(onSuggestionApproved).toHaveBeenCalledWith("applied");
    expect(testState.invalidateSuggestions).toHaveBeenCalledWith(
      testState.queryClient,
    );
  });

  it("sends the suggested file changes the reviewer keeps with edited content", async () => {
    testState.approveSuggestion.mutateAsync.mockResolvedValue({
      outcome: "applied",
    });
    render(
      <SkillManifestDialog
        mode="approve-suggestion"
        open
        onOpenChange={() => {}}
        suggestionId="suggestion_a"
        initialContent={UPDATED_MANIFEST}
        supportingFileChanges={[
          suggestedFileChange("rollback", "references/rollback.md"),
          suggestedFileChange("guide", "references/guide.md"),
        ]}
      />,
    );

    const field = screen.getByRole("region", {
      name: "Changes to other files",
    });
    expect(within(field).getByText(/2 of 2 kept/)).toBeTruthy();
    fireEvent.click(
      within(field).getByRole("checkbox", {
        name: "Keep the change to references/guide.md",
      }),
    );
    expect(within(field).getByText(/1 of 2 kept/)).toBeTruthy();
    fireEvent.click(
      screen.getByRole("button", { name: "Approve edited suggestion" }),
    );

    await waitFor(() => {
      expect(testState.approveSuggestion.mutateAsync).toHaveBeenCalledWith({
        request: {
          approveSkillSuggestionRequestBody: {
            id: "suggestion_a",
            content: UPDATED_MANIFEST,
            changeIds: ["rollback"],
          },
        },
      });
    });
  });

  it("sends an explicit empty selection when no file change is kept", async () => {
    testState.approveSuggestion.mutateAsync.mockResolvedValue({
      outcome: "applied",
    });
    render(
      <SkillManifestDialog
        mode="approve-suggestion"
        open
        onOpenChange={() => {}}
        suggestionId="suggestion_a"
        initialContent={UPDATED_MANIFEST}
        supportingFileChanges={[
          suggestedFileChange("rollback", "references/rollback.md"),
        ]}
      />,
    );

    fireEvent.click(
      screen.getByRole("checkbox", {
        name: "Keep the change to references/rollback.md",
      }),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Approve edited suggestion" }),
    );

    await waitFor(() => {
      expect(testState.approveSuggestion.mutateAsync).toHaveBeenCalledWith({
        request: {
          approveSkillSuggestionRequestBody: {
            id: "suggestion_a",
            content: UPDATED_MANIFEST,
            changeIds: [],
          },
        },
      });
    });
  });

  it("keeps sending the reviewed file changes if the suggestion refreshes while open", async () => {
    testState.approveSuggestion.mutateAsync.mockResolvedValue({
      outcome: "applied",
    });
    const dialog = (changeId: string, baseVersionId: string) => (
      <SkillManifestDialog
        mode="approve-suggestion"
        open
        onOpenChange={() => {}}
        suggestionId="suggestion_a"
        initialContent={UPDATED_MANIFEST}
        supportingFileChanges={[
          suggestedFileChange(changeId, "references/rollback.md"),
        ]}
        suggestionBaseVersionId={baseVersionId}
      />
    );
    const { rerender } = render(dialog("reviewed", "version_opened"));
    // A regeneration replaces the row under the same suggestion, and another
    // reviewer's partial approval rebases it onto a newer version.
    rerender(dialog("regenerated", "version_rebased"));
    fireEvent.click(
      screen.getByRole("button", { name: "Approve edited suggestion" }),
    );

    await waitFor(() => {
      expect(testState.approveSuggestion.mutateAsync).toHaveBeenCalledWith({
        request: {
          approveSkillSuggestionRequestBody: {
            id: "suggestion_a",
            content: UPDATED_MANIFEST,
            expectedBaseVersionId: "version_opened",
            changeIds: ["reviewed"],
          },
        },
      });
    });
  });

  it("tells apart two changes to the same file with the same rationale", async () => {
    testState.approveSuggestion.mutateAsync.mockResolvedValue({
      outcome: "partially_applied",
    });
    const setup = {
      ...suggestedFileChange("setup", "references/guide.md"),
      rationale: "Keep the guide current.",
      proposedDiff:
        "--- a/references/guide.md\n+++ b/references/guide.md\n@@ -1 +1 @@\n-old setup\n+new setup\n",
    };
    const cleanupChange = {
      ...suggestedFileChange("cleanup", "references/guide.md"),
      rationale: "Keep the guide current.",
      proposedDiff:
        "--- a/references/guide.md\n+++ b/references/guide.md\n@@ -9 +9 @@\n-old cleanup\n+new cleanup\n",
    };
    render(
      <SkillManifestDialog
        mode="approve-suggestion"
        open
        onOpenChange={() => {}}
        suggestionId="suggestion_a"
        initialContent={UPDATED_MANIFEST}
        supportingFileChanges={[setup, cleanupChange]}
      />,
    );

    const field = screen.getByRole("region", {
      name: "Changes to other files",
    });
    expect(within(field).getByText(/-old setup/)).toBeTruthy();
    expect(within(field).getByText(/-old cleanup/)).toBeTruthy();
    fireEvent.click(
      within(field).getByRole("checkbox", {
        name: "Keep change 2 of 2 to references/guide.md",
      }),
    );
    fireEvent.click(
      screen.getByRole("button", { name: "Approve edited suggestion" }),
    );

    await waitFor(() => {
      expect(testState.approveSuggestion.mutateAsync).toHaveBeenCalledWith({
        request: {
          approveSkillSuggestionRequestBody: {
            id: "suggestion_a",
            content: UPDATED_MANIFEST,
            changeIds: ["setup"],
          },
        },
      });
    });
  });

  it.each([
    [
      "a removed --dry-run line",
      "@@ -1,2 +1 @@\n keep\n---dry-run\n",
      "---dry-run",
    ],
    [
      "an added ++counter line",
      "@@ -1 +1,2 @@\n keep\n+++counter\n",
      "+++counter",
    ],
  ])("previews %s inside a hunk", (_label, hunk, record) => {
    const change = {
      ...suggestedFileChange("flags", "references/flags.md"),
      proposedDiff: `--- a/references/flags.md\n+++ b/references/flags.md\n${hunk}\\ No newline at end of file\n`,
    };
    render(
      <SkillManifestDialog
        mode="approve-suggestion"
        open
        onOpenChange={() => {}}
        suggestionId="suggestion_a"
        initialContent={UPDATED_MANIFEST}
        supportingFileChanges={[change]}
      />,
    );

    const field = screen.getByRole("region", {
      name: "Changes to other files",
    });
    const preview = within(field).getByText(record);
    // Only the changed record shows: no file header, context or marker.
    expect(preview.textContent).toBe(record);
  });

  it("invalidates and warns when edited approval transport fails", async () => {
    testState.approveSuggestion.mutateAsync.mockRejectedValue(
      new Error("connection lost"),
    );
    render(<ApprovalHarness />);
    fireEvent.click(
      screen.getByRole("button", { name: "Approve edited suggestion" }),
    );

    expect(
      await screen.findByText(
        /Approval status may be unknown. Review the refreshed state before retrying/,
      ),
    ).toBeTruthy();
    expect(testState.invalidateSuggestions).toHaveBeenCalledWith(
      testState.queryClient,
    );
    expect(
      screen
        .getByRole("button", { name: "Approve edited suggestion" })
        .hasAttribute("disabled"),
    ).toBe(true);
    fireEvent.click(
      screen.getByRole("button", { name: "Approve edited suggestion" }),
    );
    expect(testState.approveSuggestion.mutateAsync).toHaveBeenCalledOnce();

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Reopen approval" }));
    expect(
      screen
        .getByRole("button", { name: "Approve edited suggestion" })
        .hasAttribute("disabled"),
    ).toBe(false);
    expect(screen.queryByText(/Approval status may be unknown/)).toBeNull();
  });

  it("disables edited approval controls until cache reconciliation finishes", async () => {
    const onOpenChange = vi.fn<(open: boolean) => void>();
    testState.approveSuggestion.mutateAsync.mockResolvedValue({
      outcome: "applied",
    });
    let finishInvalidation!: () => void;
    testState.invalidateSuggestions.mockReturnValueOnce(
      new Promise<void>((resolve) => {
        finishInvalidation = resolve;
      }),
    );
    render(
      <SkillManifestDialog
        mode="approve-suggestion"
        open
        onOpenChange={onOpenChange}
        suggestionId="suggestion_a"
        initialContent={UPDATED_MANIFEST}
      />,
    );

    fireEvent.click(
      screen.getByRole("button", { name: "Approve edited suggestion" }),
    );
    await waitFor(() =>
      expect(testState.invalidateSuggestions).toHaveBeenCalled(),
    );
    expect(
      screen
        .getByRole("button", { name: "Saving..." })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(
      screen.getByRole("button", { name: "Cancel" }).hasAttribute("disabled"),
    ).toBe(true);
    expect(onOpenChange).not.toHaveBeenCalled();

    await act(async () => finishInvalidation());
    await waitFor(() => expect(onOpenChange).toHaveBeenCalledWith(false));
  });

  it("keeps a persisted invalid version in the dialog and disables repeat submission", async () => {
    testState.createChangeRequest.mutateAsync.mockResolvedValue(validResult);
    testState.create.mutateAsync.mockResolvedValue({
      ...validResult,
      version: {
        id: "version_result",
        content: INVALID_MANIFEST,
        description: "Example skill.",
        specValid: false,
        validationErrors: [
          { code: "invalid-name", field: "name", message: "Use lowercase." },
        ],
        files: [],
      },
    });
    render(<SkillManifestDialog mode="create" open onOpenChange={() => {}} />);
    fireEvent.change(screen.getByLabelText("SKILL.md content"), {
      target: { value: INVALID_MANIFEST },
    });
    fireEvent.click(screen.getByRole("button", { name: "Add skill" }));

    expect(
      await screen.findByText("Saved with validation issues."),
    ).toBeTruthy();
    expect(screen.getByText(/Use lowercase/)).toBeTruthy();
    expect(
      screen
        .getByRole("button", { name: "Propose fix" })
        .hasAttribute("disabled"),
    ).toBe(true);
    expect(screen.getByRole("button", { name: "View skill" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Continue editing" }));
    expect(
      screen.queryByText(/saving again will create another version/i),
    ).toBeNull();
    expect(screen.getByText(/A further save proposes your edit/i)).toBeTruthy();
    fireEvent.change(screen.getByLabelText("SKILL.md content"), {
      target: { value: UPDATED_MANIFEST },
    });
    expect(
      screen
        .getByRole("button", { name: "Propose fix" })
        .hasAttribute("disabled"),
    ).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Propose fix" }));
    await waitFor(() => {
      expect(testState.createChangeRequest.mutateAsync).toHaveBeenCalledWith({
        request: {
          createSkillChangeRequestRequestBody: {
            id: "skill_result",
            title: "Fix SKILL.md",
            content: UPDATED_MANIFEST,
            files: undefined,
          },
        },
      });
    });
    expect(testState.create.mutateAsync).toHaveBeenCalledTimes(1);
  });

  it("skips invalidation for a no-op and requires an edit before proposing a fix", async () => {
    testState.createChangeRequest.mutateAsync.mockResolvedValue(validResult);
    testState.create.mutateAsync.mockResolvedValue({
      ...validResult,
      createdSkill: false,
      createdVersion: false,
    });
    render(<SkillManifestDialog mode="create" open onOpenChange={() => {}} />);
    fireEvent.change(screen.getByLabelText("SKILL.md content"), {
      target: { value: VALID_MANIFEST },
    });
    fireEvent.click(screen.getByRole("button", { name: "Add skill" }));

    expect(await screen.findByText("No changes detected.")).toBeTruthy();
    expect(testState.setSkillParam).not.toHaveBeenCalled();
    expect(testState.invalidateSkills).not.toHaveBeenCalled();
    expect(testState.invalidateSkill).not.toHaveBeenCalled();
    expect(testState.invalidateVersions).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Continue editing" }));
    expect(
      screen
        .getByRole("button", { name: "Propose fix" })
        .hasAttribute("disabled"),
    ).toBe(true);
    fireEvent.change(screen.getByLabelText("SKILL.md content"), {
      target: { value: UPDATED_MANIFEST },
    });
    fireEvent.click(screen.getByRole("button", { name: "Propose fix" }));
    await waitFor(() => {
      expect(testState.createChangeRequest.mutateAsync).toHaveBeenCalledWith({
        request: {
          createSkillChangeRequestRequestBody: {
            id: "skill_result",
            title: "Fix SKILL.md",
            content: UPDATED_MANIFEST,
            files: undefined,
          },
        },
      });
    });
    expect(testState.create.mutateAsync).toHaveBeenCalledTimes(1);
  });

  it("prefills the create dialog with a SKILL.md skeleton", () => {
    render(<SkillManifestDialog mode="create" open onOpenChange={() => {}} />);

    const textarea = screen.getByLabelText("SKILL.md content");
    expect((textarea as HTMLTextAreaElement).value).toBe("");

    fireEvent.click(screen.getByRole("button", { name: "Insert template" }));

    expect((textarea as HTMLTextAreaElement).value).toBe(
      SKILL_MANIFEST_TEMPLATE,
    );
  });

  it("hides the template button outside create mode", () => {
    render(
      <SkillManifestDialog
        mode="propose"
        open
        onOpenChange={() => {}}
        skillId="skill_a"
        derivedFromVersionId="version_source"
        initialContent={UPDATED_MANIFEST}
      />,
    );

    expect(
      screen.queryByRole("button", { name: "Insert template" }),
    ).toBeNull();
  });

  it("rejects an oversized upload before reading it", async () => {
    const file = new File(
      [new Uint8Array(MAX_SKILL_MANIFEST_BYTES + 1)],
      "too-large.md",
      { type: "text/markdown" },
    );
    const read = vi.spyOn(file, "arrayBuffer");
    render(<SkillManifestDialog mode="create" open onOpenChange={() => {}} />);

    fireEvent.change(screen.getByLabelText("Upload SKILL.md"), {
      target: { files: [file] },
    });

    expect(await screen.findByText(/65,536 bytes or fewer/)).toBeTruthy();
    expect(read).not.toHaveBeenCalled();
  });

  it("does not close while a save is in flight", () => {
    const onOpenChange = vi.fn((_open: boolean): void => {});
    testState.create.isPending = true;
    render(
      <SkillManifestDialog mode="create" open onOpenChange={onOpenChange} />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onOpenChange).not.toHaveBeenCalled();
    expect(
      screen
        .getByRole("button", { name: "Insert template" })
        .hasAttribute("disabled"),
    ).toBe(true);
  });

  describe("supporting files", () => {
    it("keeps existing files by omitting them when only SKILL.md changes", async () => {
      testState.createChangeRequest.mutateAsync.mockResolvedValue(validResult);
      render(
        <SkillManifestDialog
          mode="propose"
          open
          onOpenChange={() => {}}
          skillId="skill_a"
          derivedFromVersionId="version_source"
          initialContent={VALID_MANIFEST}
          existingFiles={existingFiles}
        />,
      );
      const files = screen.getByRole("region", { name: "Supporting files" });
      expect(within(files).getByText("references/REFERENCE.md")).toBeTruthy();
      expect(within(files).getByText("Script")).toBeTruthy();

      fireEvent.change(screen.getByLabelText("SKILL.md content"), {
        target: { value: UPDATED_MANIFEST },
      });
      proposeChange();

      await waitFor(() =>
        expect(
          testState.createChangeRequest.mutateAsync,
        ).toHaveBeenCalledOnce(),
      );
      const body = lastProposalBody();
      expect(body.content).toBe(UPDATED_MANIFEST);
      expect(body.files).toBeUndefined();
      expect(testState.queryClient.fetchQuery).not.toHaveBeenCalled();
    });

    it("sends the kept files' stored bytes after a file is removed", async () => {
      testState.createChangeRequest.mutateAsync.mockResolvedValue(validResult);
      const stored = strToU8("# Ref");
      testState.queryClient.fetchQuery.mockResolvedValue({ content: stored });
      render(
        <SkillManifestDialog
          mode="propose"
          open
          onOpenChange={() => {}}
          skillId="skill_a"
          derivedFromVersionId="version_source"
          initialContent={VALID_MANIFEST}
          existingFiles={existingFiles}
        />,
      );

      fireEvent.click(
        screen.getByRole("button", { name: "Remove scripts/run.sh" }),
      );
      expect(screen.queryByText("scripts/run.sh")).toBeNull();
      proposeChange();

      await waitFor(() =>
        expect(
          testState.createChangeRequest.mutateAsync,
        ).toHaveBeenCalledOnce(),
      );
      expect(testState.queryClient.fetchQuery).toHaveBeenCalledOnce();
      expect(testState.queryClient.fetchQuery).toHaveBeenCalledWith(
        expect.objectContaining({
          queryKey: expect.arrayContaining([
            expect.objectContaining({
              skillId: "skill_a",
              versionId: "version_source",
              path: "references/REFERENCE.md",
            }),
          ]),
        }),
      );
      expect(lastProposalBody().files).toEqual([
        {
          path: "references/REFERENCE.md",
          content: stored,
          contentType: "text/markdown; charset=utf-8",
        },
      ]);
    });

    it("blocks cancelling or saving again while kept files are read", async () => {
      testState.createChangeRequest.mutateAsync.mockResolvedValue(validResult);
      let finishRead: (value: { content: Uint8Array }) => void = () => {};
      testState.queryClient.fetchQuery.mockReturnValue(
        new Promise((resolve) => {
          finishRead = resolve;
        }),
      );
      const onOpenChange = vi.fn<(open: boolean) => void>();
      render(
        <SkillManifestDialog
          mode="propose"
          open
          onOpenChange={onOpenChange}
          skillId="skill_a"
          derivedFromVersionId="version_source"
          initialContent={VALID_MANIFEST}
          existingFiles={existingFiles}
        />,
      );
      fireEvent.click(
        screen.getByRole("button", { name: "Remove scripts/run.sh" }),
      );
      proposeChange();

      const cancel = await screen.findByRole("button", { name: "Cancel" });
      await waitFor(() => expect(cancel.hasAttribute("disabled")).toBe(true));
      fireEvent.click(cancel);
      fireEvent.click(screen.getByRole("button", { name: "Saving..." }));
      expect(onOpenChange).not.toHaveBeenCalled();

      await act(async () => {
        finishRead({ content: strToU8("# Ref") });
        await Promise.resolve();
      });
      await waitFor(() =>
        expect(
          testState.createChangeRequest.mutateAsync,
        ).toHaveBeenCalledOnce(),
      );
      expect(testState.queryClient.fetchQuery).toHaveBeenCalledOnce();
    });

    it("sends an empty list when every file is removed", async () => {
      testState.createChangeRequest.mutateAsync.mockResolvedValue(validResult);
      render(
        <SkillManifestDialog
          mode="propose"
          open
          onOpenChange={() => {}}
          skillId="skill_a"
          derivedFromVersionId="version_source"
          initialContent={VALID_MANIFEST}
          existingFiles={existingFiles.slice(0, 1)}
        />,
      );
      fireEvent.click(
        screen.getByRole("button", { name: "Remove references/REFERENCE.md" }),
      );
      proposeChange();

      await waitFor(() =>
        expect(
          testState.createChangeRequest.mutateAsync,
        ).toHaveBeenCalledOnce(),
      );
      expect(lastProposalBody().files).toEqual([]);
    });

    it("creates a skill from a zip and warns when the folder name differs", async () => {
      testState.create.mutateAsync.mockResolvedValue(validResult);
      render(
        <SkillManifestDialog mode="create" open onOpenChange={() => {}} />,
      );

      fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
        target: {
          files: [
            zipFile({
              "example-main/SKILL.md": VALID_MANIFEST,
              "example-main/scripts/run.py": "print(1)",
            }),
          ],
        },
      });

      expect(await screen.findByText("scripts/run.py")).toBeTruthy();
      expect(
        (screen.getByLabelText("SKILL.md content") as HTMLTextAreaElement)
          .value,
      ).toBe(VALID_MANIFEST);
      expect(
        screen.getByText(/named "example" but its folder is "example-main"/),
      ).toBeTruthy();

      fireEvent.click(screen.getByRole("button", { name: "Add skill" }));
      await waitFor(() =>
        expect(testState.create.mutateAsync).toHaveBeenCalledOnce(),
      );
      const body = testState.create.mutateAsync.mock.calls[0]?.[0] as {
        request: {
          createSkillRequestBody: {
            files: { path: string; content: Uint8Array }[];
          };
        };
      };
      const sent = body.request.createSkillRequestBody.files;
      expect(sent.map((f) => f.path)).toEqual(["scripts/run.py"]);
      expect(new TextDecoder().decode(sent[0]?.content)).toBe("print(1)");
    });

    it.each([
      [
        "a file over 5 MB",
        { "example/assets/big.bin": "x".repeat(5 * 1024 * 1024 + 1) },
        /must be 5 MB or smaller/,
        "Remove assets/big.bin",
      ],
      [
        "a case-only duplicate",
        { "example/Ref.md": "a", "example/ref.md": "b" },
        /differ only by letter case/,
        "Remove ref.md",
      ],
    ])(
      "shows %s as an error and blocks saving until it is fixed",
      async (_label, files, message, removeLabel) => {
        testState.create.mutateAsync.mockResolvedValue(validResult);
        render(
          <SkillManifestDialog mode="create" open onOpenChange={() => {}} />,
        );
        fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
          target: {
            files: [zipFile({ "example/SKILL.md": VALID_MANIFEST, ...files })],
          },
        });

        const problems = await screen.findByRole("alert", {
          name: "Supporting file problems",
        });
        const error = within(problems).getByText(message);
        expect(error.className).toContain("text-default-destructive");
        expect(error.className).not.toContain("text-stone-800");
        const submit = screen.getByRole("button", { name: "Add skill" });
        expect((submit as HTMLButtonElement).disabled).toBe(true);
        fireEvent.click(submit);
        expect(testState.create.mutateAsync).not.toHaveBeenCalled();

        fireEvent.click(screen.getByRole("button", { name: removeLabel }));
        expect(
          screen.queryByRole("alert", { name: "Supporting file problems" }),
        ).toBeNull();
        expect((submit as HTMLButtonElement).disabled).toBe(false);
      },
      20_000,
    );

    it("saves real bytes for files kept from an over-limit upload", async () => {
      testState.create.mutateAsync.mockResolvedValue(validResult);
      const entries: Record<string, string> = {
        "example/SKILL.md": VALID_MANIFEST,
      };
      for (let i = 0; i <= 100; i += 1) {
        entries[`example/refs/${String(i).padStart(3, "0")}.md`] = `ref ${i}`;
      }
      render(
        <SkillManifestDialog mode="create" open onOpenChange={() => {}} />,
      );
      fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
        target: { files: [zipFile(entries)] },
      });
      expect(
        await screen.findByText(/at most 100 supporting files/),
      ).toBeTruthy();

      fireEvent.click(
        screen.getByRole("button", { name: "Remove refs/100.md" }),
      );
      expect(screen.queryByText(/at most 100 supporting files/)).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: "Add skill" }));

      await waitFor(() =>
        expect(testState.create.mutateAsync).toHaveBeenCalledOnce(),
      );
      const body = testState.create.mutateAsync.mock.calls[0]?.[0] as {
        request: {
          createSkillRequestBody: {
            files: { path: string; content: Uint8Array }[];
          };
        };
      };
      const sent = body.request.createSkillRequestBody.files;
      expect(sent).toHaveLength(100);
      for (const file of sent) {
        const index = Number(/refs\/(\d+)\.md/.exec(file.path)?.[1]);
        expect(new TextDecoder().decode(file.content)).toBe(`ref ${index}`);
      }
      // Role queries over 101 file rows are slow in jsdom when the suite
      // runs in parallel.
    }, 20_000);

    it("blocks saving the previous draft after an upload fails", async () => {
      testState.create.mutateAsync.mockResolvedValue(validResult);
      render(
        <SkillManifestDialog mode="create" open onOpenChange={() => {}} />,
      );
      fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
        target: {
          files: [
            zipFile({
              "example/SKILL.md": VALID_MANIFEST,
              "example/notes.md": "a",
            }),
          ],
        },
      });
      expect(await screen.findByText("notes.md")).toBeTruthy();

      const oversized = zipFile({ "example/SKILL.md": VALID_MANIFEST });
      Object.defineProperty(oversized, "size", { value: 33 * 1024 * 1024 });
      fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
        target: { files: [oversized] },
      });
      const alert = await screen.findByRole("alert");
      expect(alert.textContent).toContain("Archives must be 32 MB or smaller");
      const save = screen.getByRole("button", { name: "Add skill" });
      expect(save.hasAttribute("disabled")).toBe(true);
      fireEvent.click(save);
      expect(testState.create.mutateAsync).not.toHaveBeenCalled();

      fireEvent.click(within(alert).getByRole("button", { name: "Dismiss" }));
      expect(screen.queryByRole("alert")).toBeNull();
      expect(save.hasAttribute("disabled")).toBe(false);
    });

    it("keeps the error for an oversized SKILL.md when an older bundle finishes reading", async () => {
      const bundle = await deferredZip({
        "SKILL.md": UPDATED_MANIFEST,
        "notes.md": "Notes",
      });
      render(
        <SkillManifestDialog
          mode="create"
          open
          onOpenChange={() => {}}
          initialContent={VALID_MANIFEST}
        />,
      );
      fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
        target: { files: [bundle.file] },
      });
      fireEvent.change(screen.getByLabelText("Upload SKILL.md"), {
        target: {
          files: [
            new File(
              [new Uint8Array(MAX_SKILL_MANIFEST_BYTES + 1)],
              "SKILL.md",
              { type: "text/markdown" },
            ),
          ],
        },
      });
      await bundle.finish();

      expect(screen.getByRole("alert").textContent).toContain(
        "65,536 bytes or fewer",
      );
      expect(
        screen.getByLabelText<HTMLTextAreaElement>("SKILL.md content").value,
      ).toBe(VALID_MANIFEST);
      expect(screen.queryByText("notes.md")).toBeNull();
    });

    it("locks the draft while a bundle is being read", async () => {
      const bundle = await deferredZip({
        "SKILL.md": UPDATED_MANIFEST,
        "notes.md": "Notes",
      });
      render(
        <SkillManifestDialog
          mode="propose"
          open
          onOpenChange={() => {}}
          skillId="skill_a"
          derivedFromVersionId="version_source"
          initialContent={VALID_MANIFEST}
          existingFiles={existingFiles}
        />,
      );
      const manifest =
        screen.getByLabelText<HTMLTextAreaElement>("SKILL.md content");
      fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
        target: { files: [bundle.file] },
      });
      // The bundle replaces the draft when it lands, so an edit made now
      // would be lost.
      expect(manifest.disabled).toBe(true);
      expect(
        screen
          .getByRole("button", { name: "Remove scripts/run.sh" })
          .hasAttribute("disabled"),
      ).toBe(true);

      await bundle.finish();
      expect(await screen.findByText("notes.md")).toBeTruthy();
      expect(manifest.disabled).toBe(false);
      expect(manifest.value).toBe(UPDATED_MANIFEST);
      expect(
        screen
          .getByRole("button", { name: "Remove notes.md" })
          .hasAttribute("disabled"),
      ).toBe(false);
    });

    it("reports a zip without SKILL.md", async () => {
      render(
        <SkillManifestDialog mode="create" open onOpenChange={() => {}} />,
      );
      fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
        target: { files: [zipFile({ "notes.md": "# Notes" })] },
      });
      expect(await screen.findByText(/No SKILL.md found/)).toBeTruthy();
    });

    it("blocks saving files that break the path rules", async () => {
      render(
        <SkillManifestDialog mode="create" open onOpenChange={() => {}} />,
      );
      fireEvent.change(screen.getByLabelText("Upload skill .zip"), {
        target: {
          files: [
            zipFile({
              "SKILL.md": VALID_MANIFEST,
              "Ref.md": "a",
              "ref.md": "b",
            }),
          ],
        },
      });

      expect(
        await screen.findByText(/differ only by letter case/),
      ).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Add skill" }));
      expect(testState.create.mutateAsync).not.toHaveBeenCalled();
    });

    it("leaves files alone when approving a suggestion", () => {
      render(<ApprovalHarness />);
      expect(screen.queryByLabelText("Upload skill .zip")).toBeNull();
      expect(screen.queryByLabelText("Upload skill folder")).toBeNull();
      expect(
        screen.queryByRole("region", { name: "Supporting files" }),
      ).toBeNull();
    });
  });
});
