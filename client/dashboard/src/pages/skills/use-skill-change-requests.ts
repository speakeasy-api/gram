import type { SkillChangeRequest } from "@gram/client/models/components/skillchangerequest.js";
import type { SkillVersion } from "@gram/client/models/components/skillversion.js";
import { useSkillChangeRequestsInfinite } from "@gram/client/react-query/skillChangeRequests.js";
import { useSkillVersionsInfinite } from "@gram/client/react-query/skillVersions.js";
import { useMemo } from "react";
import { useDrainSkillPages } from "./use-drain-skill-pages";

/** The path segment that names the suggested edit among a skill's changes. */
export const SUGGESTION_CHANGE_ID = "suggestion";

const CHANGE_REQUEST_STATUSES = ["open", "merged", "closed"] as const;
export type ChangeRequestStatus = (typeof CHANGE_REQUEST_STATUSES)[number];

export function isChangeRequestStatus(
  value: string | null | undefined,
): value is ChangeRequestStatus {
  return CHANGE_REQUEST_STATUSES.some((status) => status === value);
}

const PAGE_SIZE = 50;

type ChangeRequestPages = {
  changeRequests: SkillChangeRequest[];
  /** The change request named by `stopAtId`, once a loaded page holds it. */
  found: SkillChangeRequest | undefined;
  /** True once every page is loaded. */
  complete: boolean;
  /** False until the first page is known. */
  loaded: boolean;
  isFetching: boolean;
  /** Set only when nothing could be loaded. */
  error: Error | null;
  /** A later page failed, so the list is cut short. */
  incomplete: boolean;
  refetch: () => void;
  loadMore: () => void;
};

/**
 * A skill's change requests in one status, newest first, with every page
 * loaded. The API hands them out a page at a time; searching, filtering and
 * sorting in the browser are only right over the whole list, so this keeps
 * fetching until it has it. With `stopAtId` it stops as soon as that change
 * request turns up.
 */
function useChangeRequestPages(
  skillId: string,
  status: ChangeRequestStatus,
  { enabled = true, stopAtId }: { enabled?: boolean; stopAtId?: string } = {},
): ChangeRequestPages {
  const query = useSkillChangeRequestsInfinite(
    { id: skillId, status, limit: PAGE_SIZE },
    undefined,
    { throwOnError: false, enabled },
  );
  const changeRequests = useMemo(
    () => query.data?.pages.flatMap((page) => page.result.changeRequests) ?? [],
    [query.data],
  );
  const found = stopAtId
    ? changeRequests.find((changeRequest) => changeRequest.id === stopAtId)
    : undefined;
  useDrainSkillPages({
    active: enabled && !found,
    hasNextPage: query.hasNextPage,
    isFetchingNextPage: query.isFetchingNextPage,
    isFetchNextPageError: query.isFetchNextPageError,
    fetchNextPage: query.fetchNextPage,
  });

  return {
    changeRequests,
    found,
    complete: !!query.data && !query.hasNextPage,
    loaded: !query.isPending,
    isFetching: query.isFetching,
    error: query.data ? null : query.error,
    incomplete: query.isFetchNextPageError,
    refetch: () => void query.refetch(),
    loadMore: () => void query.fetchNextPage(),
  };
}

export type SkillChangeRequestList = Omit<ChangeRequestPages, "found">;

/** Every change request a skill has in one status, newest first. */
export function useSkillChangeRequestList(
  skillId: string,
  status: ChangeRequestStatus,
): SkillChangeRequestList {
  return useChangeRequestPages(skillId, status);
}

export type SkillChangeRequestLookup = {
  changeRequest: SkillChangeRequest | undefined;
  /** True once the change request is found, or every list has been searched. */
  loaded: boolean;
  error: Error | null;
};

/**
 * One change request by id, in whatever status it now has. There is no
 * endpoint for a single change request, so this reads the lists: the open
 * ones first, since that is what a reviewer usually opens, and the merged and
 * closed ones only when it is not among them.
 */
export function useSkillChangeRequest(
  skillId: string,
  changeRequestId: string | undefined,
): SkillChangeRequestLookup {
  const wanted = !!changeRequestId;
  const open = useChangeRequestPages(skillId, "open", {
    enabled: wanted,
    stopAtId: changeRequestId,
  });
  const resolved = wanted && !open.found && open.complete;
  const merged = useChangeRequestPages(skillId, "merged", {
    enabled: resolved,
    stopAtId: changeRequestId,
  });
  const closed = useChangeRequestPages(skillId, "closed", {
    enabled: resolved,
    stopAtId: changeRequestId,
  });

  const changeRequest = open.found ?? merged.found ?? closed.found;
  const error = open.error ?? merged.error ?? closed.error;
  const searched =
    open.complete &&
    (merged.complete || merged.incomplete) &&
    (closed.complete || closed.incomplete);
  return {
    changeRequest,
    loaded: !wanted || !!changeRequest || searched || !!error,
    error: changeRequest ? null : error,
  };
}

export type SkillVersionLookup = {
  /** The versions found so far, by id. */
  versions: ReadonlyMap<string, SkillVersion>;
  /** True once every wanted version is found, or there are no more to read. */
  loaded: boolean;
  error: Error | null;
};

/**
 * The skill versions with the given ids. Versions also come a page at a
 * time, newest first, so this reads back through them until it has each one.
 */
export function useSkillVersionsById(
  skillId: string,
  ids: readonly (string | undefined)[],
): SkillVersionLookup {
  const wanted = ids.filter((id): id is string => !!id);
  const enabled = wanted.length > 0;
  const query = useSkillVersionsInfinite({ id: skillId }, undefined, {
    throwOnError: false,
    enabled,
  });
  const versions = useMemo(
    () =>
      new Map(
        (query.data?.pages.flatMap((page) => page.result.versions) ?? []).map(
          (version) => [version.id, version],
        ),
      ),
    [query.data],
  );
  const missing = wanted.some((id) => !versions.has(id));
  useDrainSkillPages({
    active: enabled && missing,
    hasNextPage: query.hasNextPage,
    isFetchingNextPage: query.isFetchingNextPage,
    isFetchNextPageError: query.isFetchNextPageError,
    fetchNextPage: query.fetchNextPage,
  });
  const exhausted =
    (!!query.data && !query.hasNextPage) || query.isFetchNextPageError;
  const error = query.data ? null : query.error;
  return {
    versions,
    loaded: !enabled || !missing || exhausted || !!error,
    error,
  };
}
