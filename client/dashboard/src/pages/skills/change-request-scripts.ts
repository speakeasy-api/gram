import type { SkillChangeRequest } from "@gram/client/models/components/skillchangerequest.js";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { isSkillScript } from "./skill-files";

/**
 * The scripts a change request adds or changes, compared with the skill's
 * current version. These are what a reviewer must read before a merge, since
 * a merged script reaches every agent that gets the skill.
 */
export function changedScriptPaths(
  changeRequest: Pick<SkillChangeRequest, "files">,
  current: Pick<SkillVersion, "files">,
): string[] {
  const currentDigests = new Map(
    (current.files ?? []).map((file) => [file.path, file.sha256]),
  );
  return (changeRequest.files ?? [])
    .filter(
      (file) =>
        isSkillScript(file.path) &&
        currentDigests.get(file.path) !== file.sha256,
    )
    .map((file) => file.path);
}
