import { useEffect, useRef } from "react";

export type ReturnFocusHandlers = {
  onOpenAutoFocus: () => void;
  onCloseAutoFocus: (event: Event) => void;
};

/**
 * Sheets opened from the address have no trigger, so on closing focus goes to the listed row
 * whose `attribute` is `key`, else back to what had it when the sheet opened, else to the
 * list's first row. A pointer click need not focus the row, so the row comes first. Focus
 * taken meanwhile, another sheet still open, a page or filters changed from the sheet, and a
 * `skip` that answers true are left alone.
 */
export function useReturnFocus(
  key: string | null,
  attribute: `data-${string}`,
  params: readonly string[],
  skip?: () => boolean,
): ReturnFocusHandlers {
  const opener = useRef<HTMLElement | null>(null);
  const openedAt = useRef<string | null>(null);
  const lastKey = useRef(key);
  useEffect(() => {
    if (key) lastKey.current = key;
  }, [key]);
  return {
    // Runs before the sheet moves focus into itself.
    onOpenAutoFocus: () => {
      const active = document.activeElement;
      opener.current =
        active instanceof HTMLElement && active !== document.body
          ? active
          : null;
      openedAt.current = placeWithout(params);
    },
    onCloseAutoFocus: (event) => {
      event.preventDefault();
      const from = opener.current;
      const samePlace = openedAt.current === placeWithout(params);
      opener.current = null;
      openedAt.current = null;
      const active = document.activeElement;
      if (!samePlace || (active && active !== document.body)) return;
      if (skip?.()) return;
      // Another sheet still open keeps focus inside itself.
      if (document.querySelector('[data-slot="sheet-content"]')) return;
      const rows = [
        ...document.querySelectorAll<HTMLElement>(`[${attribute}]`),
      ];
      const row = rows.find(
        (el) => el.getAttribute(attribute) === lastKey.current,
      );
      const candidates = [
        row && control(row),
        from?.isConnected ? from : null,
        ...rows.map(control),
      ];
      // A hidden candidate cannot take focus, so the next one is tried.
      for (const target of candidates) {
        target?.focus();
        if (target && document.activeElement === target) return;
      }
    },
  };
}

/** The page and its query, without the sheet's own parameters. */
function placeWithout(params: readonly string[]): string {
  const search = new URLSearchParams(window.location.search);
  for (const param of params) search.delete(param);
  search.sort();
  return `${window.location.pathname}?${search}`;
}

/** A row that is not itself focusable opens from its first button or link. */
function control(row: HTMLElement): HTMLElement | null {
  return row.tabIndex >= 0
    ? row
    : row.querySelector<HTMLElement>("button, a[href]");
}
