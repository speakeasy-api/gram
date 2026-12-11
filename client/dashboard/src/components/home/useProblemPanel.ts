import {
  PROBLEM_LINK_PARAMS,
  PROBLEM_PARAM,
  PROBLEM_SERVER_PARAM,
  PROBLEM_SIGN_IN_PARAM,
} from "@/pages/mcp-sessions/connection-health/filters";
import { connectionProblemScope } from "@/pages/mcp-sessions/connection-health/links";
import type { ProjectSuspectedProblem } from "@/pages/mcp-sessions/connection-health/types";
import { useCallback, useEffect, useState } from "react";
import { useSearchParams } from "react-router";
import { useConnectionProblems } from "./useConnectionProblems";

// The most problems the API lists; a linked problem may sit below the card's rows.
const LOOKUP_ROWS = 100;

export type ProblemScope = { providerId: string; serverId?: string };

export type ProblemPanel = {
  /**
   * The open problem and where its panel reads it. `placing` while only the link
   * has placed it, so a refusal there waits for the list before closing.
   */
  open: { id: string; scope: ProblemScope; placing: boolean } | null;
  /** Opens a problem the panel can read, with where it reads it in the link. */
  show: (problem: ProjectSuspectedProblem) => void;
  close: () => void;
  /** Records that the problem's read was refused where the panel reads it. */
  refuse: (id: string, scope: ProblemScope) => void;
};

/**
 * The suspected problem open over the Overview, from `?problem=`. A link that
 * names where to read the problem opens it at once, and its own read says
 * whether it is still listed. A link with only the id waits for the list to
 * place it, and one the Overview cannot place, one no longer listed, or a list
 * the viewer may no longer read clears the parameter.
 */
export function useProblemPanel(
  connections: ReturnType<typeof useConnectionProblems>,
): ProblemPanel {
  const [searchParams, setSearchParams] = useSearchParams();
  // `?problem=` with no value is cleared like an unknown id.
  const id = searchParams.get(PROBLEM_PARAM) || null;
  const empty = searchParams.get(PROBLEM_PARAM) === "";
  const linked = linkedScope(searchParams);
  const listed = id ? connections.problems.find((p) => p.id === id) : undefined;
  const lookUp =
    !!id &&
    !listed &&
    connections.visible &&
    !connections.pending &&
    !connections.error &&
    connections.total > connections.problems.length;
  const lookup = useConnectionProblems(LOOKUP_ROWS, lookUp);
  const found =
    listed ?? (lookUp ? lookup.problems.find((p) => p.id === id) : undefined);
  const foundAt = found ? connectionProblemScope(found) : null;
  // A cached row that disagrees with the link waits for its list's refresh.
  const unconfirmed =
    !!found &&
    !!linked &&
    !(foundAt && sameScope(foundAt, linked)) &&
    (listed ? connections.fetching : lookup.fetching);
  const row = unconfirmed ? undefined : found;
  // The list's placement wins over the link's; one it cannot place here is not opened.
  const placed = row ? foundAt : null;
  const scope = row ? placed : linked;

  // Kept once placed, so a refresh that drops the problem leaves the panel to say so.
  const [kept, setKept] = useState<{
    id: string;
    scope: ProblemScope;
    fromList: boolean;
  } | null>(null);
  if (
    id &&
    scope &&
    (kept?.id !== id ||
      !sameScope(kept.scope, scope) ||
      kept.fromList !== !!row)
  )
    setKept({ id, scope, fromList: !!row });
  // A place only a link gave holds while the address still names it.
  const keptHere =
    kept?.id === id &&
    (kept.fromList || (!!linked && sameScope(linked, kept.scope)));

  // The list has answered, or failed, with no refresh in flight behind cached rows.
  const listDone =
    !connections.pending &&
    !connections.fetching &&
    (!lookUp || (!lookup.pending && !lookup.fetching));
  // A miss counts only once the list has answered.
  const settled = listDone && !connections.error && (!lookUp || !lookup.error);
  // A denial closes it, even over a placement kept from before. `visible` holds from
  // the moment the list may be read, so a linked problem is read alongside the list.
  const open =
    id && kept && keptHere && connections.visible && (!lookUp || lookup.visible)
      ? {
          id,
          scope: kept.scope,
          placing: !kept.fromList && !listDone,
        }
      : null;
  const stray =
    !id &&
    (searchParams.has(PROBLEM_SIGN_IN_PARAM) ||
      searchParams.has(PROBLEM_SERVER_PARAM));
  const [refusal, setRefusal] = useState<string | null>(null);
  if (!id && refusal) setRefusal(null);
  const refused =
    !!open && !open.placing && refusal === placeKey(open.id, open.scope);
  const unplaceable =
    empty ||
    stray ||
    refused ||
    (!!id && (!open || (!!row && !placed)) && settled);
  // A link that names another place is corrected to the list's, so a copy reads it there.
  const moved =
    !unplaceable && !!id && !!placed && !!linked && !sameScope(placed, linked)
      ? placed
      : null;

  const setOpen = useCallback(
    (next: { id: string; scope: ProblemScope } | null) =>
      setSearchParams(
        (prev) => withProblem(prev, next),
        // Only opening adds a history entry, so Back closes the panel.
        { replace: !next },
      ),
    [setSearchParams],
  );
  // One write decides the address, so a correction cannot undo a clearing.
  const movedTo = moved?.providerId;
  const movedServer = moved?.serverId;
  useEffect(() => {
    if (unplaceable) {
      setOpen(null);
    } else if (id && movedTo) {
      setSearchParams(
        (prev) =>
          withProblem(prev, {
            id,
            scope: movedServer
              ? { providerId: movedTo, serverId: movedServer }
              : { providerId: movedTo },
          }),
        { replace: true },
      );
    }
  }, [unplaceable, id, movedTo, movedServer, setOpen, setSearchParams]);

  return {
    open,
    show: useCallback(
      (problem: ProjectSuspectedProblem) => {
        const at = connectionProblemScope(problem);
        if (at) setOpen({ id: problem.id, scope: at });
      },
      [setOpen],
    ),
    close: useCallback(() => setOpen(null), [setOpen]),
    refuse: useCallback(
      (id: string, at: ProblemScope) => setRefusal(placeKey(id, at)),
      [],
    ),
  };
}

/** The address with the problem's parameters set to `next`, or dropped. */
function withProblem(
  prev: URLSearchParams,
  next: { id: string; scope: ProblemScope } | null,
): URLSearchParams {
  const params = new URLSearchParams(prev);
  for (const key of PROBLEM_LINK_PARAMS) params.delete(key);
  if (next) {
    params.set(PROBLEM_PARAM, next.id);
    params.set(PROBLEM_SIGN_IN_PARAM, next.scope.providerId);
    if (next.scope.serverId)
      params.set(PROBLEM_SERVER_PARAM, next.scope.serverId);
  }
  return params;
}

/** Where the link says to read its problem, when it says. */
function linkedScope(params: URLSearchParams): ProblemScope | null {
  const providerId = params.get(PROBLEM_SIGN_IN_PARAM);
  if (!providerId) return null;
  const serverId = params.get(PROBLEM_SERVER_PARAM);
  return serverId ? { providerId, serverId } : { providerId };
}

function placeKey(id: string, scope: ProblemScope): string {
  return JSON.stringify([id, scope.providerId, scope.serverId ?? null]);
}

export function sameScope(a: ProblemScope, b: ProblemScope): boolean {
  return a.providerId === b.providerId && a.serverId === b.serverId;
}
