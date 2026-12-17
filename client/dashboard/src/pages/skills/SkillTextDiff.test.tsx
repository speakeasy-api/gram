import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import SkillTextDiff from "./SkillTextDiff";

const testState = vi.hoisted(() => ({
  mobile: false,
  options: [] as unknown[],
  langs: [] as string[][],
}));

vi.mock("@/hooks/use-mobile", () => ({ useIsMobile: () => testState.mobile }));
vi.mock("@/components/diffs/provider", () => ({
  HighlightProvider: ({
    children,
    langs,
  }: {
    children: ReactNode;
    langs: string[];
  }) => {
    testState.langs.push(langs);
    return <div>{children}</div>;
  },
}));
vi.mock("@/components/ui/hooks/useConfig", () => ({
  useConfig: () => ({ theme: "light" }),
}));
vi.mock("@pierre/diffs/react", () => ({
  MultiFileDiff: ({ options }: { options: unknown }) => {
    testState.options.push(options);
    return <div data-testid="diff" />;
  },
}));

afterEach(() => {
  cleanup();
  testState.options = [];
  testState.langs = [];
});

describe("SkillTextDiff", () => {
  it("renders exactly one split diff on desktop", () => {
    testState.mobile = false;
    render(
      <SkillTextDiff
        oldContent="old"
        newContent="new"
        oldLabel="a"
        newLabel="b"
      />,
    );
    expect(screen.getAllByTestId("diff")).toHaveLength(1);
    expect(testState.options).toEqual([
      expect.objectContaining({ diffStyle: "split" }),
    ]);
    expect(testState.langs).toEqual([["markdown"]]);
  });

  it("renders exactly one unified diff on mobile", () => {
    testState.mobile = true;
    render(
      <SkillTextDiff
        oldContent="old"
        newContent="new"
        oldLabel="a"
        newLabel="b"
      />,
    );
    expect(screen.getAllByTestId("diff")).toHaveLength(1);
    expect(testState.options).toEqual([
      expect.objectContaining({ diffStyle: "unified" }),
    ]);
  });

  it("keeps the file header unless the caller names the file itself", () => {
    testState.mobile = false;
    const { unmount } = render(
      <SkillTextDiff
        oldContent="old"
        newContent="new"
        oldLabel="a"
        newLabel="b"
      />,
    );
    expect(testState.options).toEqual([
      expect.objectContaining({ disableFileHeader: false }),
    ]);
    unmount();
    testState.options = [];

    render(
      <SkillTextDiff
        oldContent="old"
        newContent="new"
        oldLabel="a"
        newLabel="b"
        embedded
      />,
    );
    expect(testState.options).toEqual([
      expect.objectContaining({ disableFileHeader: true }),
    ]);
  });

  it("reports how many lines the diff adds and removes", () => {
    const onStats =
      vi.fn<(stats: { additions: number; deletions: number }) => void>();
    const { rerender } = render(
      <SkillTextDiff
        oldContent={"one\ntwo\nthree\n"}
        newContent={"one\n2\nthree\nfour\n"}
        oldLabel="notes.md"
        newLabel="notes.md"
        onStats={onStats}
      />,
    );
    expect(onStats).toHaveBeenCalledTimes(1);
    expect(onStats).toHaveBeenCalledWith({ additions: 2, deletions: 1 });

    // The same texts with a new callback are not a new result.
    rerender(
      <SkillTextDiff
        oldContent={"one\ntwo\nthree\n"}
        newContent={"one\n2\nthree\nfour\n"}
        oldLabel="notes.md"
        newLabel="notes.md"
        onStats={(stats) => onStats(stats)}
      />,
    );
    expect(onStats).toHaveBeenCalledTimes(1);
  });
});
