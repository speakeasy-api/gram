import { useEffect } from "react";
import { useLocation } from "react-router";
import { scrollWithinPage } from "@/lib/scroll-within-page";

/** How long the page must stop resizing before a deep link lets go. */
const SETTLE_MS = 2000;
/** The longest a deep link waits for its target or holds it in place. */
const MAX_HOLD_MS = 10_000;
const NO_ALIASES: Readonly<Record<string, string>> = {};

/**
 * Scrolls a settings page to the section its URL hash names, when the hash is
 * one of `ids`. Pass a module-level array: a new one each render would
 * re-run the scroll. `aliases` maps a section's former hash to its current
 * id, so links saved before a rename still land on it; pass it at module
 * level too. `ready` holds the scroll until late-mounting sections
 * are on the page, so a cold-load deep link finds its target.
 *
 * Sections above the target can still grow as their own data loads, so for a
 * moment after the scroll the target is held at the top, until the reader
 * scrolls themselves.
 */
export function useScrollToSettingsHash(
  ids: readonly string[],
  ready = true,
  aliases: Readonly<Record<string, string>> = NO_ALIASES,
): void {
  const location = useLocation();

  useEffect(() => {
    const hashId = location.hash.replace("#", "");
    const targetId = Object.hasOwn(aliases, hashId) ? aliases[hashId]! : hashId;
    if (!ready || !ids.includes(targetId)) {
      return;
    }

    let release = () => {};
    let waiting: MutationObserver | undefined;
    let giveUp: ReturnType<typeof setTimeout> | undefined;
    const go = (target: HTMLElement) => {
      // Only the page's scroll container moves, so a pinned header stays put.
      scrollWithinPage(target);
      release = holdInPlace(target);
    };
    const animationFrame = window.requestAnimationFrame(() => {
      const target = document.getElementById(targetId);
      if (target) {
        go(target);
        return;
      }
      // A section that mounts once its own data loads: wait for it.
      waiting = new MutationObserver(() => {
        const found = document.getElementById(targetId);
        if (!found) return;
        waiting?.disconnect();
        clearTimeout(giveUp);
        go(found);
      });
      waiting.observe(document.body, { childList: true, subtree: true });
      giveUp = setTimeout(() => waiting?.disconnect(), MAX_HOLD_MS);
    });

    return () => {
      window.cancelAnimationFrame(animationFrame);
      waiting?.disconnect();
      clearTimeout(giveUp);
      release();
    };
  }, [aliases, ids, location.hash, ready]);
}

/** Re-scrolls to `target` when content resizes, until the reader takes over. */
function holdInPlace(target: HTMLElement): () => void {
  const scroller =
    target.parentElement?.closest<HTMLElement>("[data-page-bound]");
  const content = scroller?.firstElementChild;
  if (!scroller || !content || typeof ResizeObserver === "undefined") {
    return () => {};
  }
  // The observer reports once on observe with nothing changed; acting on it
  // would cut the smooth scroll short.
  let first = true;
  let quiet: ReturnType<typeof setTimeout> | undefined;
  const resize = new ResizeObserver(() => {
    if (first) {
      first = false;
      return;
    }
    scrollWithinPage(target, { behavior: "auto" });
    // Hold until the page stops changing, not for a fixed time.
    clearTimeout(quiet);
    quiet = setTimeout(stop, SETTLE_MS);
  });
  resize.observe(content);
  const stop = () => {
    resize.disconnect();
    clearTimeout(quiet);
    clearTimeout(cap);
    for (const event of ["wheel", "touchstart", "keydown", "pointerdown"]) {
      scroller.removeEventListener(event, stop);
    }
  };
  quiet = setTimeout(stop, SETTLE_MS);
  const cap = setTimeout(stop, MAX_HOLD_MS);
  for (const event of ["wheel", "touchstart", "keydown", "pointerdown"]) {
    scroller.addEventListener(event, stop, { passive: true });
  }
  return stop;
}
