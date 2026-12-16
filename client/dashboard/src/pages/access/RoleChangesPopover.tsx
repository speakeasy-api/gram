import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from "@/components/ui/Popover";
import { AlertTriangle, Minus, Plus } from "lucide-react";
import type { JSX } from "react";

import type { RoleReadback } from "./roleReadbackModel";

/**
 * The save bar's "N unsaved changes", opening a short list of what they are.
 */
export function RoleChangesPopover({
  readback,
  count,
  isEditing,
  memberCount,
}: {
  readback: RoleReadback;
  count: number;
  isEditing: boolean;
  memberCount: number;
}): JSX.Element {
  return (
    <div className="flex items-center gap-3">
      <span
        className="bg-warning size-2 shrink-0 rounded-full"
        aria-hidden="true"
      />
      <Popover>
        <PopoverTrigger asChild>
          <button
            type="button"
            className="focus-visible:ring-ring cursor-pointer text-sm underline underline-offset-4 focus-visible:ring-1 focus-visible:outline-none"
          >
            {count} unsaved {count === 1 ? "change" : "changes"}
          </button>
        </PopoverTrigger>
        <PopoverContent
          side="top"
          align="start"
          collisionPadding={16}
          aria-label="What changed"
          className="flex w-96 max-w-[calc(100vw-2rem)] flex-col gap-3"
        >
          <div>
            <div className="text-sm font-medium">What changed</div>
            {isEditing && memberCount > 0 && (
              <p className="text-muted-foreground text-xs">
                Applies to {memberCount}{" "}
                {memberCount === 1 ? "member" : "members"} as soon as you save.
              </p>
            )}
          </div>
          {readback.changes.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              Nothing here changes what the role can do.
            </p>
          ) : (
            <ul className="flex max-h-72 flex-col gap-1.5 overflow-y-auto text-sm">
              {readback.changes.map((item) => (
                <li key={item.id} className="flex items-start gap-2">
                  {item.kind === "add" ? (
                    <Plus
                      aria-label="Added"
                      className="mt-0.5 size-4 shrink-0 text-emerald-700 dark:text-emerald-500"
                    />
                  ) : (
                    <Minus
                      aria-label="Removed"
                      className="text-destructive mt-0.5 size-4 shrink-0"
                    />
                  )}
                  <span className="min-w-0 flex-1 break-words">
                    {item.text}
                  </span>
                </li>
              ))}
            </ul>
          )}
          {readback.warnings.map((warning) => (
            <p key={warning} className="flex items-start gap-2 text-sm">
              <AlertTriangle
                aria-hidden="true"
                className="text-warning mt-0.5 size-4 shrink-0"
              />
              <span className="min-w-0 flex-1">{warning}</span>
            </p>
          ))}
        </PopoverContent>
      </Popover>
    </div>
  );
}
