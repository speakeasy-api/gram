import { useState } from "react";
import {
  draftFromSeconds,
  parseDurationLimit,
  type DurationLimitDraft,
} from "./durationLimit";
import type { DurationUnit } from "@/pages/mcp/x/tabs/settings/sections/authentication/sessionSettings";

function storedLimit(seconds: number | undefined): number | undefined {
  return seconds !== undefined && seconds > 0 ? seconds : undefined;
}

/** Whether a draft stands for the given saved limit, whatever its bound. */
function draftMatches(
  draft: DurationLimitDraft,
  seconds: number | undefined,
): boolean {
  const parsed = parseDurationLimit(draft, { maximumSeconds: Infinity });
  return parsed.ok && parsed.seconds === storedLimit(seconds);
}

type DraftState = {
  resetKey: string;
  saved: number | undefined;
  draft: DurationLimitDraft;
  /** Whether the person has changed the draft since it last took a saved value. */
  touched: boolean;
  /** Whether a save was sent since the draft last took a saved value. */
  submitted: boolean;
  /** Whether the person changed the draft after that save was sent. */
  editedAfterSubmit: boolean;
};

/**
 * One session limit's draft, kept in step with its saved value. When the
 * saved value changes (after a save's refetch, or another admin's change), the
 * draft follows it unless it holds a real pending edit: one that differs from
 * the previous saved value, or one made after a save was sent (such as typing
 * back to the old value while that save was in flight). A draft that was
 * touched but still means the previous saved value (an emptied amount over no
 * limit, a changed unit) is not a pending edit and follows the new value, so
 * saving another field never clears a limit someone else just set. A new
 * `resetKey` (another record) always starts over.
 */
export function useDurationLimitDraft(
  savedSeconds: number | undefined,
  { resetKey, emptyUnit }: { resetKey: string; emptyUnit?: DurationUnit },
): {
  draft: DurationLimitDraft;
  setDraft: (next: DurationLimitDraft) => void;
  /** Back to the saved value. */
  discard: () => void;
  /** Whether the draft differs from the saved value as shown. */
  edited: boolean;
  /** Call when a save that includes this field's draft is sent. */
  markSubmitted: () => void;
} {
  const [state, setState] = useState<DraftState>(() => ({
    resetKey,
    saved: savedSeconds,
    draft: draftFromSeconds(savedSeconds, emptyUnit),
    touched: false,
    submitted: false,
    editedAfterSubmit: false,
  }));

  let current = state;
  if (state.resetKey !== resetKey || state.saved !== savedSeconds) {
    const pendingEdit =
      !draftMatches(state.draft, state.saved) || state.editedAfterSubmit;
    const keep =
      state.resetKey === resetKey &&
      state.touched &&
      pendingEdit &&
      !draftMatches(state.draft, savedSeconds);
    current = keep
      ? {
          ...state,
          saved: savedSeconds,
          submitted: false,
          editedAfterSubmit: false,
        }
      : {
          resetKey,
          saved: savedSeconds,
          draft: draftFromSeconds(savedSeconds, emptyUnit),
          touched: false,
          submitted: false,
          editedAfterSubmit: false,
        };
    // Adjusting state during render: React re-renders before painting, so the
    // stale draft never shows.
    setState(current);
  }

  const savedDraft = draftFromSeconds(current.saved, emptyUnit);
  return {
    draft: current.draft,
    setDraft: (next) =>
      setState((prev) => ({
        ...prev,
        draft: next,
        touched: true,
        editedAfterSubmit: prev.submitted,
      })),
    discard: () =>
      setState((prev) => ({
        ...prev,
        draft: draftFromSeconds(prev.saved, emptyUnit),
        touched: false,
        submitted: false,
        editedAfterSubmit: false,
      })),
    markSubmitted: () =>
      setState((prev) => ({
        ...prev,
        submitted: true,
        editedAfterSubmit: false,
      })),
    edited:
      current.draft.amount !== savedDraft.amount ||
      current.draft.unit !== savedDraft.unit,
  };
}
