import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/Tooltip";
import { cn } from "@/lib/utils";

/** Text that shows more on hover: dotted at rest, solid and full colour on
 * hover or while its tooltip is open. */
export const HOVER_HINT_CLASS =
  "underline decoration-dotted underline-offset-[3px] transition-colors motion-reduce:transition-none hover:text-foreground hover:decoration-solid data-[state=delayed-open]:text-foreground data-[state=delayed-open]:decoration-solid data-[state=instant-open]:text-foreground data-[state=instant-open]:decoration-solid";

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
  return (
    <>
      <Tooltip>
        <TooltipTrigger asChild>
          <span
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
        {/* Below the ID, so it never covers the row's name or "Used on".
            One line where the viewport allows; it wraps only past that. */}
        <TooltipContent
          side="bottom"
          align="start"
          className="w-max max-w-[calc(100vw-2rem)] font-mono"
        >
          {full}
        </TooltipContent>
      </Tooltip>
      <span className="sr-only">{full}</span>
    </>
  );
}
