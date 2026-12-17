import { TooltipProvider } from "@/components/ui/Tooltip";
import {
  cleanup,
  fireEvent,
  render as renderRaw,
  screen,
} from "@testing-library/react";
import { strToU8 } from "fflate";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { compareSkillTreeEntries } from "./skill-files";
import { SkillFileList, SkillFileViewer } from "./SkillFiles";

type TreeOptions = {
  paths: string[];
  initialSelectedPaths: string[];
  labels: {
    gitStatusTitles: Record<string, string>;
    containsGitStatusTitle: string;
  };
  onSelectionChange: (paths: string[]) => void;
};

const testState = vi.hoisted(() => ({
  data: undefined as { content: Uint8Array } | undefined,
  treeOptions: undefined as TreeOptions | undefined,
  selected: [] as string[],
}));

// The real tree renders into a shadow root that jsdom cannot lay out, so the
// tests check what the component hands the tree and how it reacts to it.
vi.mock("@pierre/trees/react", () => ({
  useFileTree: (options: TreeOptions) => {
    testState.treeOptions ??= options;
    return {
      model: {
        resetPaths: () => undefined,
        scrollToPath: () => undefined,
        setGitStatus: () => undefined,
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

vi.mock("@gram/client/react-query/skillVersionFile.js", () => ({
  useSkillVersionFile: () => ({
    data: testState.data,
    isPending: !testState.data,
    error: null,
  }),
}));
vi.mock("@/elements/components/Markdown", () => ({
  Markdown: ({ children }: { children: string }) => (
    <div data-testid="markdown">{children}</div>
  ),
}));
vi.mock("@/components/diffs/provider", () => ({
  HighlightProvider: ({ children }: { children: ReactNode }) => (
    <div>{children}</div>
  ),
}));
vi.mock("@pierre/diffs/react", () => ({
  File: ({ file }: { file: { contents: string; lang: string } }) => (
    <pre data-testid="code" data-language={file.lang}>
      {file.contents}
    </pre>
  ),
}));

function render(ui: ReactNode) {
  return renderRaw(<TooltipProvider>{ui}</TooltipProvider>);
}

const createObjectURL = vi.fn<(blob: Blob) => string>(() => "blob:preview");

beforeEach(() => {
  createObjectURL.mockClear();
  vi.stubGlobal(
    "URL",
    Object.assign(class extends URL {}, {
      createObjectURL,
      revokeObjectURL: vi.fn<(url: string) => void>(),
    }),
  );
});

afterEach(() => {
  cleanup();
  testState.data = undefined;
  testState.treeOptions = undefined;
  testState.selected = [];
  vi.unstubAllGlobals();
});

const file = (path: string, contentType: string) => ({
  path,
  contentType,
  sha256: "a".repeat(64),
  sizeBytes: 2048,
});

const entry = (path: string, isDirectory = false) => {
  const segments = path.split("/");
  return {
    path,
    isDirectory,
    segments,
    basename: segments.at(-1)!,
    depth: segments.length - 1,
  };
};

describe("compareSkillTreeEntries", () => {
  it("puts SKILL.md first, then folders, then files by name", () => {
    const sorted = [
      entry("zeta.txt"),
      entry("scripts/run.sh"),
      entry("SKILL.md"),
      entry("references", true),
      entry("alpha.txt"),
      entry("references/REFERENCE.md"),
      entry("scripts", true),
    ]
      .sort(compareSkillTreeEntries)
      .map((item) => item.path);
    expect(sorted).toEqual([
      "SKILL.md",
      "references",
      "references/REFERENCE.md",
      "scripts",
      "scripts/run.sh",
      "alpha.txt",
      "zeta.txt",
    ]);
  });
});

describe("SkillFileList", () => {
  const files = [
    file("references/REFERENCE.md", "text/markdown"),
    file("scripts/run.sh", "text/x-shellscript"),
  ];

  it("gives the tree every path and reports a picked file", () => {
    const onSelect = vi.fn<(path: string) => void>();
    render(
      <SkillFileList
        files={files}
        selectedPath="SKILL.md"
        onSelect={onSelect}
      />,
    );
    expect(screen.getByTestId("tree")).toBeTruthy();
    expect(testState.treeOptions?.paths).toEqual([
      "SKILL.md",
      "references/REFERENCE.md",
      "scripts/run.sh",
    ]);
    expect(testState.treeOptions?.initialSelectedPaths).toEqual(["SKILL.md"]);
    expect(testState.selected).toEqual(["SKILL.md"]);

    testState.treeOptions?.onSelectionChange(["scripts/run.sh"]);
    expect(onSelect).toHaveBeenCalledWith("scripts/run.sh");
  });

  it("ignores folders, multi-selection and the already open file", () => {
    const onSelect = vi.fn<(path: string) => void>();
    render(
      <SkillFileList
        files={files}
        selectedPath="SKILL.md"
        onSelect={onSelect}
      />,
    );
    testState.treeOptions?.onSelectionChange(["scripts/"]);
    testState.treeOptions?.onSelectionChange(["SKILL.md"]);
    testState.treeOptions?.onSelectionChange(["SKILL.md", "scripts/run.sh"]);
    expect(onSelect).not.toHaveBeenCalled();
  });

  it("names a version's tree, and words its marks as the work of a change", () => {
    render(
      <SkillFileList
        files={files}
        selectedPath="SKILL.md"
        onSelect={() => undefined}
      />,
    );
    expect(
      screen.getByRole("navigation", { name: "Skill files" }),
    ).toBeTruthy();
    expect(testState.treeOptions?.labels).toEqual({
      gitStatusTitles: {
        added: "Added by this change",
        modified: "Changed by this change",
        deleted: "Removed by this change",
      },
      containsGitStatusTitle: "Holds files this change touches",
    });
  });

  it("lists only the given files, under the caller's name, when SKILL.md is left out", () => {
    render(
      <SkillFileList
        files={[{ path: "scripts/run.sh" }]}
        manifest={false}
        selectedPath="scripts/run.sh"
        onSelect={() => undefined}
        label="Changed files"
      />,
    );
    expect(
      screen.getByRole("navigation", { name: "Changed files" }),
    ).toBeTruthy();
    expect(testState.treeOptions?.paths).toEqual(["scripts/run.sh"]);
  });
});

describe("SkillFileViewer", () => {
  it("renders Markdown files as Markdown", () => {
    testState.data = { content: strToU8("# Reference") };
    render(
      <SkillFileViewer
        skillId="skill_a"
        versionId="version_a"
        file={file("references/REFERENCE.md", "text/markdown; charset=utf-8")}
      />,
    );
    expect(screen.getByTestId("markdown").textContent).toBe("# Reference");
  });

  it("renders code with highlighting", () => {
    testState.data = { content: strToU8("print(1)") };
    render(
      <SkillFileViewer
        skillId="skill_a"
        versionId="version_a"
        file={file("scripts/run.py", "text/x-python; charset=utf-8")}
      />,
    );
    const code = screen.getByTestId("code");
    expect(code.textContent).toBe("print(1)");
    expect(code.getAttribute("data-language")).toBe("python");
  });

  it("shows SVG source instead of rendering it, whatever the extension case", () => {
    testState.data = { content: strToU8("<svg></svg>") };
    render(
      <SkillFileViewer
        skillId="skill_a"
        versionId="version_a"
        file={file("assets/LOGO.SVG", "image/svg+xml")}
      />,
    );
    expect(screen.queryByRole("img")).toBeNull();
    const code = screen.getByTestId("code");
    expect(code.textContent).toBe("<svg></svg>");
    expect(code.getAttribute("data-language")).toBe("xml");
  });

  it("never renders SVG as an image, whatever the file name", () => {
    testState.data = { content: strToU8("<svg></svg>") };
    render(
      <SkillFileViewer
        skillId="skill_a"
        versionId="version_a"
        file={file("assets/fixture.bin", "image/svg+xml")}
      />,
    );
    expect(screen.queryByRole("img")).toBeNull();
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it("previews raster images inline", () => {
    testState.data = { content: new Uint8Array([0x89, 0x50, 0x4e, 0x47]) };
    render(
      <SkillFileViewer
        skillId="skill_a"
        versionId="version_a"
        file={file("assets/logo.png", "IMAGE/PNG; foo=bar")}
      />,
    );
    expect(screen.getByRole("img", { name: "assets/logo.png" })).toBeTruthy();
    expect(createObjectURL).toHaveBeenCalledOnce();
  });

  it("points binary files at the skill download", () => {
    testState.data = { content: new Uint8Array([0, 1, 2, 3]) };
    render(
      <SkillFileViewer
        skillId="skill_a"
        versionId="version_a"
        file={file("assets/data.bin", "application/octet-stream")}
      />,
    );
    expect(screen.getByText("No preview for this file type")).toBeTruthy();
    expect(screen.getByText("Download the skill to inspect it.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Download/ })).toBeNull();
    expect(screen.queryByRole("radio", { name: "Source view" })).toBeNull();
  });

  it("switches a Markdown file between rendered and source", () => {
    testState.data = { content: strToU8("# Reference") };
    render(
      <SkillFileViewer
        skillId="skill_a"
        versionId="version_a"
        file={file("references/REFERENCE.md", "text/markdown")}
      />,
    );
    expect(screen.getByTestId("markdown")).toBeTruthy();
    fireEvent.click(screen.getByRole("radio", { name: "Source view" }));
    expect(screen.queryByTestId("markdown")).toBeNull();
    const code = screen.getByTestId("code");
    expect(code.textContent).toBe("# Reference");
    expect(code.getAttribute("data-language")).toBe("markdown");
  });
});
