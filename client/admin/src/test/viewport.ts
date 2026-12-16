import { act } from "@testing-library/react";
import { vi } from "vitest";

/**
 * Answers every `max-width` media query as a phone does. Returns a setter that
 * rotates the window past the breakpoint and back. The caller unstubs globals.
 */
export function stubNarrowWindow(): (narrow: boolean) => void {
  let narrow = true;
  const listeners = new Set<() => void>();
  const matchMedia = window.matchMedia.bind(window);
  vi.stubGlobal("matchMedia", (query: string) => {
    if (!query.includes("max-width")) return matchMedia(query);
    return {
      get matches() {
        return narrow;
      },
      media: query,
      addEventListener: (_: string, listener: () => void) =>
        listeners.add(listener),
      removeEventListener: (_: string, listener: () => void) =>
        listeners.delete(listener),
    };
  });
  return (next) =>
    act(() => {
      narrow = next;
      for (const listener of listeners) listener();
    });
}
