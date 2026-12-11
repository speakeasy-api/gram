import { cn } from "@/lib/utils";

/** Said once on a health surface while the server hides people. */
export function PeopleHiddenNotice({
  className,
}: {
  className?: string;
}): JSX.Element {
  return (
    <p className={cn("text-muted-foreground text-sm", className)}>
      People are hidden during support access.
    </p>
  );
}
