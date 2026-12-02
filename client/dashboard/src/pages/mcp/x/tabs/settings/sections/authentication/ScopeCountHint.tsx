import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/Tooltip";
import { cn } from "@/lib/utils";
import { useRef, useState } from "react";
import { HOVER_HINT_CLASS } from "./ClientIdHint";
import { HINT_BELOW, type HintPlacement, placeHint } from "./hintPlacement";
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
  const [placement, setPlacement] = useState<HintPlacement>(HINT_BELOW);
  const place = (open: boolean) => {
    if (!open || !trigger.current) return;
    const longest = Math.max(0, ...layout.shown.map((label) => label.length));
    setPlacement(
      placeHint(trigger.current, {
        // Monospace 12px is about 7.2px a character.
        width:
          scopes.length === 0
            ? 320
            : layout.columns * longest * 7.2 + (layout.columns - 1) * 24 + 26,
        height:
          scopes.length === 0
            ? 40
            : 18 + layout.rows * 20 + (layout.more ? 24 : 0),
      }),
    );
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
          sideOffset={placement.sideOffset}
          alignOffset={placement.alignOffset}
          align="start"
          collisionPadding={16}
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
