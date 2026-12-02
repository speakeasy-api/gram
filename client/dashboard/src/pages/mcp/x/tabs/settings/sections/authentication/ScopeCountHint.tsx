import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/Tooltip";
import { cn } from "@/lib/utils";
import { useRef, useState } from "react";
import { HOVER_HINT_CLASS } from "./ClientIdHint";
import { scopeCountLabel, scopeListLayout } from "./startingSignInRow";

const NO_SCOPES_MEANING =
  "Requests what the MCP server asks for at each sign-in.";

/**
 * A sign-in's scope count, with its scopes on hover and every one of them for
 * screen readers.
 */
export function ScopeCountHint({
  scopes,
  className,
}: {
  scopes: string[];
  className?: string;
}): JSX.Element {
  const count = scopeCountLabel(scopes.length);
  const layout = scopeListLayout(scopes);
  const spoken =
    scopes.length === 0
      ? `${count}. ${NO_SCOPES_MEANING}`
      : `${count}: ${layout.labels.join(", ")}`;
  const trigger = useRef<HTMLSpanElement>(null);
  const [placement, setPlacement] = useState<{
    side: "top" | "bottom";
    offset: number;
  }>({ side: "bottom", offset: 4 });
  // Below the count where it fits. Above, it clears the whole row, so the
  // list never covers the row's name.
  const place = (open: boolean) => {
    const el = trigger.current;
    if (!open || !el) return;
    const box = el.getBoundingClientRect();
    const height =
      scopes.length === 0 ? 40 : 18 + layout.rows * 20 + (layout.more ? 24 : 0);
    if (window.innerHeight - box.bottom - 16 >= height) {
      setPlacement({ side: "bottom", offset: 4 });
      return;
    }
    const row = el.closest('[role="option"]')?.getBoundingClientRect();
    setPlacement({ side: "top", offset: (row ? box.top - row.top : 0) + 4 });
  };
  return (
    <>
      <Tooltip onOpenChange={place}>
        <TooltipTrigger asChild>
          <span
            ref={trigger}
            aria-hidden="true"
            className={cn(
              "inline-block whitespace-nowrap",
              HOVER_HINT_CLASS,
              className,
            )}
          >
            {count}
          </span>
        </TooltipTrigger>
        <TooltipContent
          side={placement.side}
          sideOffset={placement.offset}
          align="start"
          className="w-max max-w-[calc(100vw-2rem)] px-3 py-2"
        >
          {scopes.length === 0 ? (
            NO_SCOPES_MEANING
          ) : (
            <>
              <ul
                className="grid grid-flow-col gap-x-6 font-mono text-xs leading-5"
                style={{
                  gridTemplateColumns: `repeat(${layout.columns}, minmax(0, max-content))`,
                  gridTemplateRows: `repeat(${layout.rows}, auto)`,
                }}
              >
                {layout.shown.map((label, i) => (
                  <li key={`${i}-${label}`} className="truncate">
                    {label}
                  </li>
                ))}
              </ul>
              {layout.more > 0 ? (
                <p className="mt-1 text-xs leading-5 opacity-70">
                  and {layout.more} more
                </p>
              ) : null}
            </>
          )}
        </TooltipContent>
      </Tooltip>
      <span className="sr-only">{spoken}</span>
    </>
  );
}
