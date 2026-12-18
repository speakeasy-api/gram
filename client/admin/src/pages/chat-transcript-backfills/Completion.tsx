import type { JSX } from "react";

import { Skeleton } from "@/components/ui/skeleton";

import { sealedPercent } from "./backfillModel";

// How many of the messages of one organization or project are encrypted.
export function Completion({
  name,
  sealed,
  total,
  failed = false,
}: {
  name: string;
  sealed: number | undefined;
  total: number | undefined;
  failed?: boolean;
}): JSX.Element {
  if (total === undefined || sealed === undefined) {
    if (failed)
      return <span className="text-sm text-muted-foreground">Not counted</span>;
    return <Skeleton className="h-5 w-full" />;
  }
  if (total === 0) {
    return <span className="text-sm text-muted-foreground">No messages</span>;
  }
  const done = sealedPercent(sealed, total);
  return (
    <div className="flex items-center gap-3 tabular-nums">
      <div
        className="h-2 flex-1 overflow-hidden rounded-full bg-muted"
        role="progressbar"
        aria-label={`${name} encrypted`}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={done}
      >
        <div
          className="h-full rounded-full bg-emerald-500 transition-[width]"
          style={{ width: `${done}%` }}
        />
      </div>
      <span className="w-12 text-right text-sm font-medium">{done}%</span>
      <span className="w-44 text-right text-xs text-muted-foreground">
        {sealed.toLocaleString()} of {total.toLocaleString()}
      </span>
    </div>
  );
}
