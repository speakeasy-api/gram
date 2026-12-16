import type { SkillVersion } from "@gram/client/models/components/skillversion.js";

const CREATED = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
});

/**
 * Names a version in one line: the first six characters of its hash, the day
 * it was created, and how many files it holds (SKILL.md included).
 */
export function versionLabel(version: SkillVersion): string {
  const fileCount = version.files.length + 1;
  return [
    version.canonicalSha256.slice(0, 6),
    CREATED.format(version.createdAt),
    `${fileCount} ${fileCount === 1 ? "file" : "files"}`,
  ].join(" · ");
}
