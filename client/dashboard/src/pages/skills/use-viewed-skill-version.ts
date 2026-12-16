import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { useSkillVersionsInfinite } from "@gram/client/react-query/skillVersions.js";
import { useQueryState } from "nuqs";
import { useEffect, useMemo } from "react";

type ViewedSkillVersion = {
  /** Loaded versions, newest first. */
  versions: SkillVersion[];
  versionsQuery: ReturnType<typeof useSkillVersionsInfinite>;
  /**
   * The version on screen: the one `?version=` names, or the current version
   * when the URL names none. Undefined while a linked version is still being
   * looked up, and when that lookup failed, so the current version is never
   * shown in its place.
   */
  viewedVersion: SkillVersion | undefined;
  /** The linked version sits on a page of the list that is still loading. */
  resolving: boolean;
  /**
   * A page of the list failed to load before the linked version was found.
   * Nobody knows yet whether that version exists, so nothing is shown.
   */
  lookupFailed: boolean;
  /** A failed lookup is being tried again. */
  retryingLookup: boolean;
  /** Tries a failed lookup again, from the page that failed. */
  retryLookup: () => void;
  /**
   * The whole list loaded and the linked version is not in it, so the current
   * version is shown.
   */
  linkMissing: boolean;
  setVersionParam: (id: string | null) => Promise<URLSearchParams>;
};

/**
 * Resolves which version of a skill the Content tab shows from `?version=`.
 *
 * The version list loads a page at a time, and a link can name a version on a
 * page that is not loaded. This hook loads pages until it finds that version,
 * the list ends, or a page fails.
 */
export function useViewedSkillVersion(
  skillId: string,
  currentVersion: SkillVersion | undefined,
): ViewedSkillVersion {
  const [versionParam, setVersionParam] = useQueryState("version");
  const versionsQuery = useSkillVersionsInfinite({ id: skillId }, undefined, {
    throwOnError: false,
  });
  const versions = useMemo(
    () =>
      versionsQuery.data?.pages.flatMap((page) => page.result.versions) ?? [],
    [versionsQuery.data],
  );
  const linkedVersion = versionParam
    ? versions.find((version) => version.id === versionParam)
    : undefined;
  const unresolved =
    !!versionParam && versionParam !== currentVersion?.id && !linkedVersion;
  const { hasNextPage, isFetching, fetchNextPage, refetch } = versionsQuery;
  // Pages are left to load, so the linked version may be on one of them.
  const listIncomplete = !versionsQuery.data || hasNextPage;
  const resolving = unresolved && listIncomplete && !versionsQuery.isError;
  // A failed page is not proof that the version is gone. Falling back to the
  // current version here would show it, editable, under another version's URL.
  const lookupFailed = unresolved && listIncomplete && versionsQuery.isError;

  useEffect(() => {
    if (!resolving || !hasNextPage || isFetching) return;
    // A running fetch is reused, not cancelled, so two users of this hook on
    // one page never restart each other's page load.
    void fetchNextPage({ cancelRefetch: false });
  }, [resolving, hasNextPage, isFetching, fetchNextPage]);

  const retryLookup = (): void => {
    // With pages loaded, only the page that failed is asked for again.
    if (versionsQuery.data) void fetchNextPage({ cancelRefetch: false });
    else void refetch({ cancelRefetch: false });
  };

  return {
    versions,
    versionsQuery,
    viewedVersion:
      resolving || lookupFailed ? undefined : (linkedVersion ?? currentVersion),
    resolving,
    lookupFailed,
    retryingLookup: lookupFailed && isFetching,
    retryLookup,
    linkMissing: unresolved && !listIncomplete,
    setVersionParam,
  };
}
