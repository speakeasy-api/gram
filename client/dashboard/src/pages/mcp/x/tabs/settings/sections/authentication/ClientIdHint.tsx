import { SimpleTooltip } from "@/components/ui/Tooltip";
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
      <SimpleTooltip tooltip={<span className="font-mono">{full}</span>}>
        <span
          aria-hidden="true"
          className={cn(
            "inline-block max-w-full truncate font-mono",
            className,
          )}
        >
          {shown}
        </span>
      </SimpleTooltip>
      <span className="sr-only">{full}</span>
    </>
  );
}
