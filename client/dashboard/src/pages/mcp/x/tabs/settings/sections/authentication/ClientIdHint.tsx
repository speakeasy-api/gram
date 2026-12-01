import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/Tooltip";
import { cn } from "@/lib/utils";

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
