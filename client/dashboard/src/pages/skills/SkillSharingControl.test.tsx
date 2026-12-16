import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({ versionHistoryRequests: 0 }));

vi.mock("@/contexts/Auth", () => ({
  useProject: () => ({ id: "project-a", slug: "project-a" }),
}));
vi.mock("@/hooks/useRBAC", () => ({
  useRBAC: () => ({ hasScope: () => true }),
}));
vi.mock("@/hooks/useToolsetUrl", () => ({
  useCustomDomain: () => ({ domain: undefined }),
}));
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQueryClient: () => ({}),
}));
vi.mock("@gram/client/react-query/shareSkill.js", () => ({
  useShareSkillMutation: () => ({ mutateAsync: vi.fn(), isPending: false }),
}));
vi.mock("@gram/client/react-query/unshareSkill.js", () => ({
  useUnshareSkillMutation: () => ({ mutateAsync: vi.fn(), isPending: false }),
}));
vi.mock("@gram/client/react-query/skillVersions.js", () => ({
  useSkillVersions: () => {
    state.versionHistoryRequests += 1;
    return { data: undefined, isPending: true };
  },
}));

import type { Skill } from "@gram/client/models/components/skill.js";
import {
  PUBLIC_LINK_MANIFEST_ONLY_NOTE,
  SkillVisibilityControl,
} from "./SkillSharingControl";

const skill = {
  id: "skill-a",
  name: "skill-a",
  latestVersionId: "version-2",
} as unknown as Skill;

function openMenu(): void {
  fireEvent.pointerDown(screen.getByRole("button", { name: /Visibility/ }), {
    button: 0,
    ctrlKey: false,
    pointerType: "mouse",
  });
}

describe("SkillVisibilityControl", () => {
  afterEach(() => {
    cleanup();
    state.versionHistoryRequests = 0;
  });

  it("puts the SKILL.md-only note in the Public option without loading version history", () => {
    render(<SkillVisibilityControl skill={skill} />);
    openMenu();

    expect(
      screen.getByRole("menuitem", { name: /Public/ }).textContent,
    ).toContain(PUBLIC_LINK_MANIFEST_ONLY_NOTE);
    expect(state.versionHistoryRequests).toBe(0);
    // The note takes the focused item's foreground, so it stays legible on
    // the focus background as well as the resting one.
    expect(
      screen.getByText(PUBLIC_LINK_MANIFEST_ONLY_NOTE).className,
    ).toContain("group-focus:text-accent-foreground");
  });
});
