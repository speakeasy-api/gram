import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  versions: [] as Array<{ id: string; files: unknown[] }>,
}));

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
  useSkillVersions: () => ({ data: { result: { versions: state.versions } } }),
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
  beforeEach(() => {
    state.versions = [];
  });
  afterEach(() => {
    cleanup();
  });

  it("warns that public links share SKILL.md only when the latest version has supporting files", () => {
    state.versions = [
      { id: "version-2", files: [{ path: "scripts/run.py" }] },
      { id: "version-1", files: [] },
    ];
    render(<SkillVisibilityControl skill={skill} />);
    openMenu();

    expect(screen.queryByText(PUBLIC_LINK_MANIFEST_ONLY_NOTE)).not.toBeNull();
  });

  it("omits the note when the latest version is SKILL.md alone", () => {
    state.versions = [
      { id: "version-2", files: [] },
      { id: "version-1", files: [{ path: "scripts/run.py" }] },
    ];
    render(<SkillVisibilityControl skill={skill} />);
    openMenu();

    expect(screen.queryByText("Public")).not.toBeNull();
    expect(screen.queryByText(PUBLIC_LINK_MANIFEST_ONLY_NOTE)).toBeNull();
  });
});
