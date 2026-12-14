import { cn } from "@/lib/utils";

/**
 * Said once on a health surface while the server hides people. The server
 * hides people during support access and in the shared demo organization, so
 * the notice names neither.
 */
export function PeopleHiddenNotice({
  className,
}: {
  className?: string;
}): JSX.Element {
  return (
    <p className={cn("text-muted-foreground text-sm", className)}>
      People are not shown here.
    </p>
  );
}
