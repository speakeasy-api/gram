import { TooltipProvider } from "@/components/ui/Tooltip";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import {
  cleanup,
  fireEvent,
  render as renderRaw,
  screen,
  within,
} from "@testing-library/react";
import { strToU8 } from "fflate";
import { useEffect, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SkillProposalReview } from "./SkillVersionDiff";

type TreeOptions = {
  paths: string[];
  labels: {
    gitStatusTitles: Record<string, string>;
    containsGitStatusTitle: string;
  };
  onSelectionChange: (paths: string[]) => void;
};

const testState = vi.hoisted(() => ({
  stored: new Map<string, { content: Uint8Array }>(),
  fetched: new Set<string>(),
  treeOptions: undefined as TreeOptions | undefined,
  statuses: [] as { path: string; status: string }[],
  selected: [] as string[],
}));

// The real tree renders into a shadow root that jsdom cannot lay out, so the
// tests check what the review hands the tree and how it reacts to a pick.
vi.mock("@pierre/trees/react", () => ({
  useFileTree: (options: TreeOptions) => {
    testState.treeOptions ??= options;
    return {
      model: {
        resetPaths: () => undefined,
        scrollToPath: () => undefined,
        setGitStatus: (statuses: { path: string; status: string }[]) => {
          testState.statuses = statuses;
        },
        getSelectedPaths: () => testState.selected,
        getItem: (path: string) => ({
          select: () => void (testState.selected = [path]),
          deselect: () => void (testState.selected = []),
        }),
      },
    };
  },
  FileTree: () => <div data-testid="tree" />,
}));
vi.mock("@/components/ui/hooks/useConfig", () => ({
  useConfig: () => ({ theme: "light" }),
}));

function fileQuery(key: string, enabled: boolean | undefined) {
  if (enabled === false) return { isPending: true, error: null };
  testState.fetched.add(key);
  const data = testState.stored.get(key);
  return { data, isPending: !data, error: null };
}
vi.mock("@gram/client/react-query/skillVersionFile.js", () => ({
  useSkillVersionFile: (
    request: { versionId: string; path: string },
    _security: unknown,
    options: { enabled?: boolean },
  ) =>
    fileQuery(`version:${request.versionId}:${request.path}`, options.enabled),
}));
vi.mock("@gram/client/react-query/skillChangeRequestFile.js", () => ({
  useSkillChangeRequestFile: (
    request: { changeRequestId: string; path: string },
    _security: unknown,
    options: { enabled?: boolean },
  ) =>
    fileQuery(
      `change:${request.changeRequestId}:${request.path}`,
      options.enabled,
    ),
}));

// The stand-in diff reports one added line per character of the new text, so
// a test can tell the header's counts came from the diff it sits above.
vi.mock("./SkillTextDiff", () => ({
  default: function TextDiff(props: {
    oldContent: string;
    newContent: string;
    newLabel: string;
    embedded?: boolean;
    onStats?: (stats: { additions: number; deletions: number }) => void;
  }) {
    const { onStats, newContent, oldContent } = props;
    useEffect(() => {
      onStats?.({ additions: newContent.length, deletions: oldContent.length });
    }, [onStats, newContent, oldContent]);
    return (
      <pre data-testid="text-diff" data-embedded={String(props.embedded)}>
        {props.newLabel}|{oldContent}→{newContent}
      </pre>
    );
  },
}));

function render(ui: ReactNode) {
  return renderRaw(<TooltipProvider>{ui}</TooltipProvider>);
}

const scrollIntoView = vi.fn<() => void>();

beforeEach(() => {
  Element.prototype.scrollIntoView = scrollIntoView;
});

afterEach(() => {
  cleanup();
  scrollIntoView.mockClear();
  testState.stored.clear();
  testState.fetched.clear();
  testState.treeOptions = undefined;
  testState.statuses = [];
  testState.selected = [];
});

function file(path: string, sha256: string, contentType = "text/plain") {
  return { path, sha256, sizeBytes: 10, contentType };
}

function version(content: string, files: ReturnType<typeof file>[]) {
  return {
    id: "base",
    content,
    canonicalSha256: "abcdef0123456789",
    files,
  } as unknown as SkillVersion;
}

function proposal(content: string, files: ReturnType<typeof file>[]) {
  return { id: "cr_1", content, files };
}

/** The cards, as the paths they name, in the order they are shown. */
function cardPaths(): (string | null)[] {
  return screen
    .getAllByRole("region")
    .map((card) => card.getAttribute("aria-label"));
}

describe("SkillProposalReview", () => {
  it("shows only the files that differ, in the order the tree lists them", async () => {
    render(
      <SkillProposalReview
        skillId="skill_a"
        base={version("old", [
          file("scripts/run.sh", "1"),
          file("references/kept.md", "2"),
          file("gone.md", "3"),
        ])}
        proposal={proposal("new", [
          file("scripts/run.sh", "9"),
          file("references/kept.md", "2"),
          file("assets/new.txt", "4"),
        ])}
      />,
    );

    expect(screen.getByText("4 files changed")).toBeTruthy();
    expect(cardPaths()).toEqual([
      "SKILL.md",
      "assets/new.txt",
      "scripts/run.sh",
      "gone.md",
    ]);
    expect(screen.getByText("1 unchanged file not shown.")).toBeTruthy();

    // The tree holds the same files and nothing else, each with its mark.
    expect(
      screen.getByRole("navigation", { name: "Changed files" }),
    ).toBeTruthy();
    expect([...(testState.treeOptions?.paths ?? [])].sort()).toEqual([
      "SKILL.md",
      "assets/new.txt",
      "gone.md",
      "scripts/run.sh",
    ]);
    expect(testState.statuses).toEqual([
      { path: "SKILL.md", status: "modified" },
      { path: "assets/new.txt", status: "added" },
      { path: "scripts/run.sh", status: "modified" },
      { path: "gone.md", status: "deleted" },
    ]);
    expect(testState.treeOptions?.labels.gitStatusTitles).toEqual({
      added: "Added by this change",
      modified: "Changed by this change",
      deleted: "Removed by this change",
    });

    const manifest = screen.getByRole("region", { name: "SKILL.md" });
    expect((await within(manifest).findByTestId("text-diff")).textContent).toBe(
      "SKILL.md|old→new",
    );
    expect(within(manifest).getByText("Changed")).toBeTruthy();
    expect(
      within(screen.getByRole("region", { name: "gone.md" })).getByText(
        "Removed",
      ),
    ).toBeTruthy();
  });

  it("leaves SKILL.md out when only supporting files change", () => {
    render(
      <SkillProposalReview
        skillId="skill_a"
        base={version("same", [file("scripts/run.sh", "1")])}
        proposal={proposal("same", [file("scripts/run.sh", "2")])}
      />,
    );
    expect(screen.getByText("1 file changed")).toBeTruthy();
    expect(cardPaths()).toEqual(["scripts/run.sh"]);
    expect(testState.treeOptions?.paths).toEqual(["scripts/run.sh"]);
    expect(screen.getByText("1 unchanged file not shown.")).toBeTruthy();
  });

  it("diffs a supporting file between the version and the change request", async () => {
    testState.stored.set("version:base:scripts/run.sh", {
      content: strToU8("echo 1"),
    });
    testState.stored.set("change:cr_1:scripts/run.sh", {
      content: strToU8("echo 22"),
    });
    render(
      <SkillProposalReview
        skillId="skill_a"
        base={version("same", [file("scripts/run.sh", "1")])}
        proposal={proposal("same", [file("scripts/run.sh", "2")])}
      />,
    );
    const card = screen.getByRole("region", { name: "scripts/run.sh" });
    const diff = await within(card).findByTestId("text-diff");
    // The card names the file, so the diff is drawn without its own header.
    expect(diff.textContent).toBe("scripts/run.sh|echo 1→echo 22");
    expect(diff.getAttribute("data-embedded")).toBe("true");
    expect(within(card).getByText("Script")).toBeTruthy();
    expect(
      within(card).getByLabelText("7 lines added, 6 lines removed"),
    ).toBeTruthy();
  });

  it("collapses a file and opens it again", async () => {
    render(
      <SkillProposalReview
        skillId="skill_a"
        base={version("old", [file("notes.md", "1")])}
        proposal={proposal("new", [file("notes.md", "1")])}
      />,
    );
    const card = screen.getByRole("region", { name: "SKILL.md" });
    await within(card).findByTestId("text-diff");

    const toggle = within(card).getByRole("button", { name: "SKILL.md" });
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(within(card).queryByTestId("text-diff")).toBeNull();

    fireEvent.click(toggle);
    expect(await within(card).findByTestId("text-diff")).toBeTruthy();
  });

  it("opens a collapsed file when it is picked in the tree", async () => {
    render(
      <SkillProposalReview
        skillId="skill_a"
        // SKILL.md changes too, so the tree starts on it and not on notes.md.
        base={version("old", [file("notes.md", "1")])}
        proposal={proposal("new", [file("notes.md", "2")])}
      />,
    );
    const card = screen.getByRole("region", { name: "notes.md" });
    const toggle = within(card).getByRole("button", { name: "notes.md" });
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("false");

    testState.treeOptions?.onSelectionChange(["notes.md"]);
    expect(
      (
        await within(card).findByRole("button", { name: "notes.md" })
      ).getAttribute("aria-expanded"),
    ).toBe("true");
    expect(scrollIntoView).toHaveBeenCalledTimes(1);
    expect(scrollIntoView.mock.instances[0]).toBe(card);
  });

  it("opens only the first ten files, and loads the rest when they are opened", () => {
    const paths = Array.from(
      { length: 12 },
      (_, index) => `f${String(index).padStart(2, "0")}.md`,
    );
    render(
      <SkillProposalReview
        skillId="skill_a"
        base={version(
          "same",
          paths.map((path) => file(path, "1")),
        )}
        proposal={proposal(
          "same",
          paths.map((path) => file(path, "2")),
        )}
      />,
    );
    const open = screen
      .getAllByRole("button")
      .filter((button) => button.getAttribute("aria-expanded") === "true");
    expect(open.map((button) => button.textContent)).toEqual(
      paths.slice(0, 10),
    );
    expect(testState.fetched.has("version:base:f09.md")).toBe(true);
    expect(testState.fetched.has("version:base:f10.md")).toBe(false);

    fireEvent.click(screen.getByRole("button", { name: "f10.md" }));
    expect(testState.fetched.has("version:base:f10.md")).toBe(true);
    expect(testState.fetched.has("change:cr_1:f10.md")).toBe(true);
    expect(testState.fetched.has("version:base:f11.md")).toBe(false);
  });

  it("says so when the change matches the current version", () => {
    render(
      <SkillProposalReview
        skillId="skill_a"
        base={version("same", [file("notes.md", "1")])}
        proposal={proposal("same", [file("notes.md", "1")])}
      />,
    );
    expect(
      screen.getByText("Nothing differs from the current version"),
    ).toBeTruthy();
    expect(screen.queryByTestId("tree")).toBeNull();
  });
});
