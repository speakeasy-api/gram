import {
  PROBLEM_PARAM,
  useSetSearchParam,
} from "@/pages/mcp-sessions/connection-health/filters";
import { connectionProblemScope } from "@/pages/mcp-sessions/connection-health/links";
import { useCallback, useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router";
import { useConnectionProblems } from "./useConnectionProblems";

// The most problems the API lists; a linked problem may sit below the card's rows.
const LOOKUP_ROWS = 100;
const SHEET_PARAMS = [PROBLEM_PARAM];

export type ProblemScope = { providerId: string; serverId?: string };

export type ProblemPanel = {
  /** The open problem and where its panel reads it. */
  open: { id: string; scope: ProblemScope } | null;
  /** The row that opened it, which gets focus back on closing. */
  opener: { current: HTMLElement | null };
  show: (id: string, opener: HTMLElement) => void;
  close: () => void;
};

/**
 * The suspected problem open over the Overview, from `?problem=`. A problem the
 * Overview cannot place, one no longer listed, or a list the viewer may no
 * longer read clears the parameter.
 */
export function useProblemPanel(
  connections: ReturnType<typeof useConnectionProblems>,
): ProblemPanel {
  const [searchParams] = useSearchParams();
  const setParam = useSetSearchParam(SHEET_PARAMS);
  // `?problem=` with no value is cleared like an unknown id.
  const id = searchParams.get(PROBLEM_PARAM) || null;
  const empty = searchParams.get(PROBLEM_PARAM) === "";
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
  const scope = found ? connectionProblemScope(found) : null;

  // Kept once placed, so a refresh that drops the problem leaves the panel to say so.
  const [kept, setKept] = useState<{ id: string; scope: ProblemScope } | null>(
    null,
  );
  if (id && scope && (kept?.id !== id || !sameScope(kept.scope, scope)))
    setKept({ id, scope });
  // A denial closes it, even over a placement kept from before.
  const open = id && connections.visible && kept?.id === id ? kept : null;

  // A miss counts only once no refresh is in flight behind cached rows.
  const settled =
    !connections.pending &&
    !connections.fetching &&
    !connections.error &&
    (!lookUp || (!lookup.pending && !lookup.fetching && !lookup.error));
  const unplaceable = empty || (!!id && !open && settled);
  useEffect(() => {
    if (unplaceable) setParam(PROBLEM_PARAM, null);
  }, [unplaceable, setParam]);

  const opener = useRef<HTMLElement | null>(null);
  return {
    open,
    opener,
    show: useCallback(
      (next: string, from: HTMLElement) => {
        opener.current = from;
        setParam(PROBLEM_PARAM, next);
      },
      [setParam],
    ),
    close: useCallback(() => setParam(PROBLEM_PARAM, null), [setParam]),
  };
}

function sameScope(a: ProblemScope, b: ProblemScope): boolean {
  return a.providerId === b.providerId && a.serverId === b.serverId;
}
