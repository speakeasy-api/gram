import { TooltipProvider } from "@/components/ui/Tooltip";
import type { SkillChangeRequest } from "@gram/client/models/components/skillchangerequest.js";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import {
  cleanup,
  fireEvent,
  render as renderRaw,
  screen,
  waitFor,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { SkillChangeRequestPanel } from "./SkillChangeRequests";

type MergeRequest = {
  request: {
    mergeSkillChangeRequestRequestBody: {
      id: string;
      changeRequestId: string;
      revision: number;
    };
  };
};

const testState = vi.hoisted(() => ({
  merge: vi.fn<(variables: unknown) => Promise<unknown>>(),
  close: vi.fn<(variables: unknown) => Promise<unknown>>(),
  invalidate: vi.fn<() => Promise<void>>(),
  toast: vi.fn<(message: string) => void>(),
  review: [] as { baseId: string; proposalId: string }[],
  compared: [] as { older: string; newer: string }[],
}));

vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("@/contexts/Auth", () => ({
  useSession: () => ({ user: { id: "user_viewer" } }),
}));
vi.mock("@tanstack/react-query", () => ({ useQueryClient: () => ({}) }));
vi.mock("@gram/client/react-query/members.js", () => ({
  useMembers: () => ({
    data: { members: [{ id: "user_amara", name: "Amara Okafor" }] },
  }),
}));
vi.mock("@gram/client/react-query/mergeSkillChangeRequest.js", () => ({
  useMergeSkillChangeRequestMutation: () => ({ mutateAsync: testState.merge }),
}));
vi.mock("@gram/client/react-query/closeSkillChangeRequest.js", () => ({
  useCloseSkillChangeRequestMutation: () => ({ mutateAsync: testState.close }),
}));
vi.mock("./invalidate-skill-queries", () => ({
  invalidateSkillQueries: () => testState.invalidate(),
}));
vi.mock("sonner", () => ({
  toast: { success: (message: string) => testState.toast(message) },
}));
vi.mock("./SkillManifestDialog", () => ({
  SkillManifestDialog: ({ open, mode }: { open: boolean; mode: string }) =>
    open ? <div data-testid="edit-dialog">{mode}</div> : null,
}));
// The files a change touches are covered by SkillProposalReview's own tests.
vi.mock("./skill-diff-sides", () => ({
  versionSide: (version: { id: string }) => ({ label: version.id }),
  proposalSide: () => ({ label: "proposed" }),
}));
vi.mock("./SkillVersionDiff", () => ({
  SkillProposalReview: (props: {
    base: { id: string };
    proposal: { id: string };
  }) => {
    testState.review.push({
      baseId: props.base.id,
      proposalId: props.proposal.id,
    });
    return <div data-testid="review" />;
  },
  SkillChangeReview: (props: {
    older: { label: string };
    newer: { label: string };
  }) => {
    testState.compared.push({
      older: props.older.label,
      newer: props.newer.label,
    });
    return <div data-testid="compared" />;
  },
}));

function render(ui: ReactNode) {
  return renderRaw(<TooltipProvider>{ui}</TooltipProvider>);
}

afterEach(() => {
  cleanup();
  testState.merge.mockReset();
  testState.close.mockReset();
  testState.invalidate.mockReset();
  testState.toast.mockReset();
  testState.review = [];
  testState.compared = [];
});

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
  canonicalSha256: "abcdef0123456789",
  files: [file("scripts/check.sh", "1"), file("notes.md", "2")],
} as unknown as SkillVersion;

function changeRequest(
  overrides: Partial<SkillChangeRequest> = {},
): SkillChangeRequest {
  return {
    id: "cr_1",
    title: "Add a rollback step",
    description: "Nobody knew when to roll back.",
    status: "open",
    outOfDate: false,
    revision: 2,
    content: "new",
    files: [file("scripts/check.sh", "1"), file("notes.md", "2")],
    createdByUserId: "user_amara",
    createdAt: new Date("2026-12-09T10:00:00Z"),
    updatedAt: new Date("2026-12-09T10:00:00Z"),
    ...overrides,
  } as unknown as SkillChangeRequest;
}

describe("SkillChangeRequestPanel", () => {
  it("heads the review with the title, status, proposer and description", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest()}
        current={current}
      />,
    );
    expect(
      screen.getByRole("heading", { name: "Add a rollback step" }),
    ).toBeTruthy();
    expect(screen.getByText("Open")).toBeTruthy();
    expect(screen.queryByText("Stale")).toBeNull();
    expect(screen.getByText(/Proposed by Amara Okafor on /)).toBeTruthy();
    expect(screen.getByText("Nobody knew when to roll back.")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(testState.review).toContainEqual({
      baseId: "version_current",
      proposalId: "cr_1",
    });
    const merge = screen.getByRole("button", { name: "Merge" });
    expect((merge as HTMLButtonElement).disabled).toBe(false);
  });

  it("marks a stale change and will not merge it", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest({ outOfDate: true })}
        current={current}
      />,
    );
    expect(screen.getByText("Stale")).toBeTruthy();
    // The badge says it, so no banner repeats it.
    expect(screen.queryByRole("alert")).toBeNull();
    const merge = screen.getByRole("button", { name: "Merge" });
    expect((merge as HTMLButtonElement).disabled).toBe(true);
    // It can still be edited to bring it up to date, or closed.
    for (const name of ["Edit", "Close"]) {
      const button = screen.getByRole("button", { name });
      expect((button as HTMLButtonElement).disabled).toBe(false);
    }
  });

  it("puts no banner above the files, even when a script changes", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest({
          files: [file("scripts/check.sh", "9"), file("notes.md", "2")],
        })}
        current={current}
      />,
    );
    // The file's own card marks it as a script.
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByTestId("review")).toBeTruthy();
  });

  it("merges the revision on screen, says so, and reports it resolved", async () => {
    testState.merge.mockResolvedValue({});
    testState.invalidate.mockResolvedValue();
    const onResolved = vi.fn<() => void>();
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest()}
        current={current}
        onResolved={onResolved}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Merge" }));
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    const expected: MergeRequest = {
      request: {
        mergeSkillChangeRequestRequestBody: {
          id: "skill_a",
          changeRequestId: "cr_1",
          revision: 2,
        },
      },
    };
    expect(testState.merge).toHaveBeenCalledWith(expected);
    expect(testState.close).not.toHaveBeenCalled();
    expect(testState.toast).toHaveBeenCalledWith("Change merged");
    expect(testState.invalidate).toHaveBeenCalledTimes(1);
  });

  it("closes the change without merging it", async () => {
    testState.close.mockResolvedValue({});
    testState.invalidate.mockResolvedValue();
    const onResolved = vi.fn<() => void>();
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest()}
        current={current}
        onResolved={onResolved}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(onResolved).toHaveBeenCalledTimes(1));
    expect(testState.close).toHaveBeenCalledTimes(1);
    expect(testState.merge).not.toHaveBeenCalled();
    expect(testState.toast).toHaveBeenCalledWith("Change closed");
  });

  it("shows why a merge was refused and keeps the change open", async () => {
    testState.merge.mockRejectedValue(new Error("the skill has moved on"));
    testState.invalidate.mockResolvedValue();
    const onResolved = vi.fn<() => void>();
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest()}
        current={current}
        onResolved={onResolved}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Merge" }));
    expect(await screen.findByText("the skill has moved on")).toBeTruthy();
    expect(onResolved).not.toHaveBeenCalled();
    expect(testState.toast).not.toHaveBeenCalled();
    // The change is reloaded, since a refusal can mean it moved on.
    await waitFor(() => expect(testState.invalidate).toHaveBeenCalledTimes(1));
  });

  it("opens the editor for the proposed content", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest()}
        current={current}
      />,
    );
    expect(screen.queryByTestId("edit-dialog")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    expect(screen.getByTestId("edit-dialog").textContent).toBe("edit-proposal");
  });
});

describe("SkillChangeRequestPanel, once the change is decided", () => {
  const base = { ...current, id: "version_base" } as SkillVersion;
  const mergedVersion = { ...current, id: "version_merged" } as SkillVersion;
  const merged = () =>
    changeRequest({
      status: "merged",
      baseVersionId: "version_base",
      mergedVersionId: "version_merged",
      resolvedByUserId: "user_viewer",
      resolvedAt: new Date("2026-12-10T10:00:00Z"),
    });

  function expectReadOnly(): void {
    for (const name of ["Edit", "Close", "Merge"]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
    expect(screen.queryByTestId("edit-dialog")).toBeNull();
  }

  it("shows a merged change as the versions it was merged between", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={merged()}
        current={current}
        base={base}
        mergedVersion={mergedVersion}
      />,
    );
    expect(screen.getByText("Merged")).toBeTruthy();
    expect(
      screen.getByText(/Proposed by Amara Okafor on .* · Merged by you on /),
    ).toBeTruthy();
    expectReadOnly();
    // A merged change keeps no files of its own, so the version stands in.
    expect(testState.compared).toContainEqual({
      older: "version_base",
      newer: "version_merged",
    });
    expect(testState.review).toEqual([]);
  });

  it("waits for those versions before comparing anything", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={merged()}
        current={current}
        versionsLoaded={false}
      />,
    );
    expect(screen.getByText("Merged")).toBeTruthy();
    expect(testState.compared).toEqual([]);
    expect(screen.queryByText(/could not be loaded/)).toBeNull();
  });

  it("says so when a merged change's versions cannot be read", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={merged()}
        current={current}
        base={base}
      />,
    );
    expect(
      screen.getByText("The files of this change could not be loaded"),
    ).toBeTruthy();
    expect(testState.compared).toEqual([]);
  });

  it("shows a closed change against the version it was based on", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest({
          status: "closed",
          baseVersionId: "version_base",
          resolvedByUserId: "user_amara",
          resolvedAt: new Date("2026-12-10T10:00:00Z"),
        })}
        current={current}
        base={base}
      />,
    );
    expect(screen.getByText("Closed")).toBeTruthy();
    expect(screen.getByText(/· Closed by Amara Okafor on /)).toBeTruthy();
    expectReadOnly();
    expect(testState.compared).toContainEqual({
      older: "version_base",
      newer: "proposed",
    });
  });

  it("falls back to the current version when a closed change's base is gone", () => {
    render(
      <SkillChangeRequestPanel
        skillId="skill_a"
        changeRequest={changeRequest({ status: "closed" })}
        current={current}
      />,
    );
    expect(testState.compared).toContainEqual({
      older: "version_current",
      newer: "proposed",
    });
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
