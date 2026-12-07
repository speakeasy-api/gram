import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/Tooltip";
import { cn } from "@/lib/utils";
import { useRef, useState } from "react";
import { HINT_BELOW, type HintPlacement, placeHint } from "./hintPlacement";

/** Text that shows more on hover: dotted at rest, solid and full colour on
 * hover or while its tooltip is open. */
export const HOVER_HINT_CLASS =
  "underline decoration-muted-foreground/40 decoration-dotted underline-offset-[3px] transition-colors motion-reduce:transition-none hover:text-foreground hover:decoration-foreground hover:decoration-solid data-[state=delayed-open]:text-foreground data-[state=delayed-open]:decoration-foreground data-[state=delayed-open]:decoration-solid data-[state=instant-open]:text-foreground data-[state=instant-open]:decoration-foreground data-[state=instant-open]:decoration-solid";

/**
 * A client ID shortened to its start, with the full ID on hover and for
 * screen readers.
 */
export function ClientIdHint({
  shown,
  full,
  className,
}: {
  shown: string;
  full: string;
  className?: string;
}): JSX.Element {
  const trigger = useRef<HTMLSpanElement>(null);
  const [placement, setPlacement] = useState<HintPlacement>(HINT_BELOW);
  const place = (open: boolean) => {
    if (!open || !trigger.current) return;
    setPlacement(
      placeHint(trigger.current, { width: full.length * 7.2 + 26, height: 34 }),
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
              "inline-block max-w-full truncate font-mono",
              HOVER_HINT_CLASS,
              className,
            )}
          >
            {shown}
          </span>
        </TooltipTrigger>
        {/* Beside the picker, or below the ID, so it never covers the row's
            name. One line where the viewport allows. */}
        <TooltipContent
          side={placement.side}
          sideOffset={placement.sideOffset}
          alignOffset={placement.alignOffset}
          align="start"
          collisionPadding={16}
          className="w-max max-w-[calc(100vw-2rem)] font-mono"
        >
          {full}
        </TooltipContent>
      </Tooltip>
      <span className="sr-only">{full}</span>
    </>
  );
}
