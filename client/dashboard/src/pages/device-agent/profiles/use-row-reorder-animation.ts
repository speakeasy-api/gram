import { type RefObject, useCallback, useLayoutEffect, useRef } from "react";

const SLIDE_MS = 220;
const FADE_MS = 260;
const EASING = "cubic-bezier(0.2, 0, 0, 1)";

type RowReorderAnimation<T extends HTMLElement> = {
  containerRef: RefObject<T | null>;
  // Names the row the user is moving. On the next order change it fades in
  // at its new place instead of sliding there.
  markMoved: (id: string) => void;
};

// useRowReorderAnimation animates an order change: rows that make way slide
// from their old offset to the new one, and the row that was moved fades in
// where it lands. Each row carries `data-reorder-id`. Offsets are measured
// from the container, so scrolling between renders does not read as movement.
export function useRowReorderAnimation<T extends HTMLElement>(
  orderKey: string,
): RowReorderAnimation<T> {
  const containerRef = useRef<T>(null);
  const offsets = useRef(new Map<string, number>());
  const moved = useRef<string | null>(null);

  const markMoved = useCallback((id: string) => {
    moved.current = id;
  }, []);

  useLayoutEffect(() => {
    const container = containerRef.current;
    const movedId = moved.current;
    moved.current = null;
    if (!container) return;
    const reduceMotion = window.matchMedia(
      "(prefers-reduced-motion: reduce)",
    ).matches;
    const rows = container.querySelectorAll<HTMLElement>("[data-reorder-id]");
    // Measure every row before starting any animation: a running transform
    // would skew the measurement of the rows after it.
    rows.forEach((row) => row.getAnimations().forEach((a) => a.cancel()));
    const containerTop = container.getBoundingClientRect().top;
    const next = new Map<string, number>();
    const slides: Array<[HTMLElement, number]> = [];
    let fadeIn: HTMLElement | null = null;
    rows.forEach((row) => {
      const id = row.dataset.reorderId;
      if (!id) return;
      const offset = row.getBoundingClientRect().top - containerTop;
      next.set(id, offset);
      const previous = offsets.current.get(id);
      if (previous === undefined || previous === offset) return;
      if (id === movedId) fadeIn = row;
      else slides.push([row, previous - offset]);
    });
    offsets.current = next;
    if (reduceMotion) return;
    for (const [row, delta] of slides) {
      row.animate(
        [
          { transform: `translateY(${delta}px)` },
          { transform: "translateY(0)" },
        ],
        { duration: SLIDE_MS, easing: EASING },
      );
    }
    // The moved row waits for the others to make room, then appears.
    (fadeIn as HTMLElement | null)?.animate([{ opacity: 0 }, { opacity: 1 }], {
      duration: FADE_MS,
      delay: SLIDE_MS * 0.6,
      easing: EASING,
      fill: "backwards",
    });
  }, [orderKey]);

  return { containerRef, markMoved };
}
