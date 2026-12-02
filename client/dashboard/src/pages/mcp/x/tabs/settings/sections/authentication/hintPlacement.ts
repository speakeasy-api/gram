export type HintPlacement = {
  side: "top" | "bottom" | "left";
  sideOffset: number;
  alignOffset: number;
};

export const HINT_BELOW: HintPlacement = {
  side: "bottom",
  sideOffset: 4,
  alignOffset: 0,
};

const GAP = 8;
const EDGE = 16;

/**
 * Where a hint's tooltip opens. Inside a picker row it sits left of the whole
 * popover, top-aligned with the row, so it covers no rows. Elsewhere, or with
 * no room on the left, it opens below the hint, or above clearing the row.
 */
export function placeHint(
  trigger: HTMLElement,
  size: { width: number; height: number },
): HintPlacement {
  const box = trigger.getBoundingClientRect();
  const row = trigger.closest('[role="option"]')?.getBoundingClientRect();
  const popover = trigger
    .closest("[data-radix-popper-content-wrapper]")
    ?.getBoundingClientRect();
  if (row && popover && popover.left - GAP - size.width >= EDGE) {
    return {
      side: "left",
      sideOffset: box.left - popover.left + GAP,
      alignOffset: row.top - box.top,
    };
  }
  if (window.innerHeight - box.bottom - EDGE >= size.height) return HINT_BELOW;
  return {
    side: "top",
    sideOffset: (row ? box.top - row.top : 0) + 4,
    alignOffset: 0,
  };
}
