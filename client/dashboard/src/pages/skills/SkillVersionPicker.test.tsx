import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { SkillVersionPicker } from "./SkillVersionPicker";

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project_a", slug: "project" }),
}));
vi.mock("@/components/require-scope", () => ({
  RequireScope: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("./RestoreSkillVersionDialog", () => ({
  RestoreSkillVersionDialog: () => null,
}));

function makeVersion(index: number): SkillVersion {
  return {
    id: `version_${index}`,
    canonicalSha256: `${index}`.padStart(6, "0") + "abcdef",
    createdAt: new Date(Date.UTC(2026, 0, 28 - index)),
    files: [],
    specValid: true,
  } as unknown as SkillVersion;
}

afterEach(cleanup);

describe("SkillVersionPicker", () => {
  it("keeps a long version list inside the viewport and scrollable", () => {
    const versions = Array.from({ length: 20 }, (_, index) =>
      makeVersion(index),
    );
    render(
      <SkillVersionPicker
        skillId="skill_a"
        versions={versions}
        currentVersion={versions[0]!}
        viewedVersion={versions[0]!}
        onSelect={vi.fn<(version: SkillVersion) => void>()}
        hasMore
        loadingMore={false}
        onLoadMore={vi.fn<() => void>()}
      />,
    );
    fireEvent.pointerDown(
      screen.getByRole("button", { name: "Skill version" }),
      { button: 0, ctrlKey: false },
    );

    // The test DOM has no layout, so check the classes that bound the menu.
    const menu = screen.getByRole("menu");
    expect(menu.className).toContain(
      "--radix-dropdown-menu-content-available-height",
    );
    expect(menu.className).toContain("overflow-y-auto");
    // The paging action sits inside the scrolling menu, after every row.
    const items = screen.getAllByRole("menuitem");
    expect(items).toHaveLength(21);
    expect(items.at(-1)?.textContent).toBe("Load older versions");
    expect(menu.contains(items.at(-1)!)).toBe(true);
  });
});
