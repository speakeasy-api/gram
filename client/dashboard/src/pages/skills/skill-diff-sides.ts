import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import type { SkillFileMeta } from "./skill-files";

/**
 * One side of a skill diff: a complete skill tree, and where the bytes of its
 * supporting files are read from.
 */
export type SkillDiffSide = {
  /** Short name shown in the diff header. */
  label: string;
  /** The SKILL.md content. */
  content: string;
  files: ReadonlyArray<SkillFileMeta>;
  source:
    | { kind: "version"; versionId: string }
    | { kind: "change-request"; changeRequestId: string };
};

export function versionSide(version: SkillVersion): SkillDiffSide {
  return {
    label: version.canonicalSha256.slice(0, 8),
    content: version.content,
    files: version.files,
    source: { kind: "version", versionId: version.id },
  };
}

/** What a change request proposes, as one side of a comparison. */
export function proposalSide(proposal: {
  id: string;
  content: string;
  files: ReadonlyArray<SkillFileMeta>;
}): SkillDiffSide {
  return {
    label: "proposed",
    content: proposal.content,
    files: proposal.files,
    source: { kind: "change-request", changeRequestId: proposal.id },
  };
}
