// @vitest-environment node
import type { SkillEditSuggestionChange } from "@gram/client/models/components/skilleditsuggestionchange.js";
import { describe, expect, it } from "vitest";
import {
  editsManifest,
  groupSupportingFileChanges,
} from "./suggestion-changes";

function change(id: string, path: string): SkillEditSuggestionChange {
  return {
    id,
    suggestionId: "suggestion_a",
    proposedDiff: "",
    rationale: "r",
    appliesCleanly: true,
    feedbackCount: 0,
    feedbackSessionCount: 0,
    createdAt: new Date("2026-07-01T00:00:00Z"),
    path,
  };
}

describe("editsManifest", () => {
  it("treats SKILL.md and the empty path as the manifest", () => {
    expect(editsManifest(change("a", "SKILL.md"))).toBe(true);
    expect(editsManifest(change("b", ""))).toBe(true);
    expect(editsManifest(change("c", "references/guide.md"))).toBe(false);
  });
});

describe("groupSupportingFileChanges", () => {
  it("groups by file in order of first change and keeps each file's order", () => {
    const groups = groupSupportingFileChanges([
      change("manifest", "SKILL.md"),
      change("rollback-1", "references/rollback.md"),
      change("guide", "references/guide.md"),
      change("rollback-2", "references/rollback.md"),
    ]);

    expect(
      groups.map((group) => ({
        path: group.path,
        ids: group.changes.map((c) => c.id),
      })),
    ).toEqual([
      { path: "references/rollback.md", ids: ["rollback-1", "rollback-2"] },
      { path: "references/guide.md", ids: ["guide"] },
    ]);
  });

  it("returns nothing for a suggestion that only edits SKILL.md", () => {
    expect(groupSupportingFileChanges([change("a", "SKILL.md")])).toEqual([]);
  });
});
