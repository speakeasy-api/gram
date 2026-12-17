/**
 * The Content tab's link to one version of a skill. The tab shows the version
 * that `?version=` names, and its version picker offers Restore.
 */
export function skillVersionHref(
  contentHref: string,
  versionId?: string,
): string {
  return versionId
    ? `${contentHref}?version=${encodeURIComponent(versionId)}`
    : contentHref;
}
