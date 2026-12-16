import type { SkillEditSuggestionChange } from "@gram/client/models/components/skilleditsuggestionchange.js";
import { SKILL_MANIFEST_PATH } from "./skill-files";

/** Whether a proposed change edits SKILL.md rather than a supporting file. */
export function editsManifest(change: SkillEditSuggestionChange): boolean {
  return change.path === "" || change.path === SKILL_MANIFEST_PATH;
}

/** The proposed changes to one supporting file, in suggestion order. */
export type SuggestedFileGroup = {
  path: string;
  changes: SkillEditSuggestionChange[];
};

/**
 * Groups the changes to supporting files by the file they edit. Files appear
 * in the order of their first change, and each file's changes keep the
 * suggestion's order, which is the order they apply in.
 */
export function groupSupportingFileChanges(
  changes: readonly SkillEditSuggestionChange[],
): SuggestedFileGroup[] {
  const groups: SuggestedFileGroup[] = [];
  for (const change of changes) {
    if (editsManifest(change)) continue;
    const group = groups.find((candidate) => candidate.path === change.path);
    if (group) {
      group.changes.push(change);
    } else {
      groups.push({ path: change.path, changes: [change] });
    }
  }
  return groups;
}
