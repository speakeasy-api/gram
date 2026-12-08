import { cn } from "@/lib/utils";
import { Children, useId, type ReactNode } from "react";

/**
 * The card at the top of a problem or attempt panel: what happened, then an action row with the
 * Ask AI button on the left and an optional control on the right. No row when it would be empty.
 */
export function ActionCard({
  title,
  tone,
  action,
  aside,
  footer,
  children,
}: {
  title?: string;
  /** "failure" draws the red left edge; "neutral" the plain one. */
  tone: "failure" | "neutral";
  action?: ReactNode;
  aside?: ReactNode;
  /** The card's bottom section, under the action row (a disclosure's content). */
  footer?: ReactNode;
  children?: ReactNode;
}): JSX.Element {
  const id = useId();
  // Null children (a message the attempt does not have) leave no body behind.
  const hasBody = Boolean(title) || Children.toArray(children).length > 0;
  const hasRow = Boolean(action) || Boolean(aside);
  return (
    <section
      aria-labelledby={title ? id : undefined}
      aria-label={title ? undefined : "Ask AI"}
      className={cn(
        "bg-card border border-l-2",
        tone === "failure" ? "border-l-destructive" : "border-l-foreground",
      )}
    >
      {hasBody ? (
        <div className="space-y-2 px-5 py-4">
          {title ? (
            <h3 id={id} className="text-eyebrow">
              {title}
            </h3>
          ) : null}
          {children}
        </div>
      ) : null}
      {hasRow ? (
        <div
          className={cn(
            "bg-muted/30 flex flex-wrap items-center gap-x-4 gap-y-2 px-5 py-3",
            hasBody && "border-t",
            action && aside ? "justify-between" : "justify-start",
          )}
        >
          {action}
          {aside}
        </div>
      ) : null}
      {footer}
    </section>
  );
}
