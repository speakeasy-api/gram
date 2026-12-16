import { Badge } from "@/components/ui/Badge";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/components/ui/Collapsible";
import { SimpleTooltip } from "@/components/ui/Tooltip";
import { cn } from "@/lib/utils";
import { Ban, Check, ChevronDown, ChevronRight } from "lucide-react";
import { useState, type JSX, type ReactNode } from "react";

import type { RoleGrant } from "./types";

export type Grants = Record<string, RoleGrant>;
export type ProjectRef = { id: string; name: string; slug?: string };
/** Who holds the permissions being edited, for copy that does not assume members. */
export type PermissionHolder = "role" | "key";

export type CellState =
  | "on"
  | "inherited"
  | "blocked"
  | "inherited-blocked"
  | "off";

const CELL_BASE =
  "inline-flex h-8 w-9 shrink-0 items-center justify-center border align-middle text-sm transition-colors focus-visible:ring-1 focus-visible:ring-ring focus-visible:outline-none";

const CELL_STYLE: Record<CellState, string> = {
  // Emerald rather than the design system's olive success green, which reads
  // as disabled at this size. Outline only, so a full grid stays calm.
  on: "border-emerald-700 text-emerald-700 bg-card dark:border-emerald-500 dark:text-emerald-500",
  inherited: "border-foreground border-dashed text-foreground bg-card",
  blocked: "border-destructive text-destructive bg-card",
  "inherited-blocked":
    "border-destructive/40 border-dashed text-destructive/70 bg-card",
  off: "border-border hover:border-foreground/40 bg-card",
};

function CellGlyph({ state }: { state: CellState }): JSX.Element | null {
  if (state === "on" || state === "inherited") {
    return <Check aria-hidden="true" className="size-4" />;
  }
  if (state === "blocked" || state === "inherited-blocked") {
    return <Ban aria-hidden="true" className="size-4" />;
  }
  return null;
}

/** A cell as the legend shows it: the look alone, nothing to press. */
export function LegendCell({ state }: { state: CellState }): JSX.Element {
  return (
    <span
      aria-hidden="true"
      className={cn(CELL_BASE, "h-6 w-7", CELL_STYLE[state])}
    >
      <CellGlyph state={state} />
    </span>
  );
}

/**
 * One level on one row. Only what the role stores can be clicked; a tick that
 * comes from somewhere else says where in a tooltip.
 */
export function Cell({
  state,
  label,
  reason,
  onToggle,
  narrowable = false,
}: {
  state: CellState;
  /** Names the cell for assistive tech, e.g. "Connect GitHub". */
  label: string;
  /** Why an inherited cell is ticked, e.g. "Comes from Manage". */
  reason?: string;
  onToggle?: () => void;
  /**
   * An inherited tick that can still be taken away here, such as one tool of
   * a server that gets Connect from a wider row.
   */
  narrowable?: boolean;
}): JSX.Element {
  const interactive =
    !!onToggle &&
    (state === "on" ||
      state === "off" ||
      state === "blocked" ||
      (state === "inherited" && narrowable));
  const button = (
    <button
      type="button"
      aria-label={
        state === "blocked" || state === "inherited-blocked"
          ? `${label}, blocked`
          : label
      }
      aria-pressed={
        state === "on" ||
        state === "blocked" ||
        // A dashed tick that can be unticked here is as pressed as it looks.
        (state === "inherited" && narrowable)
      }
      aria-disabled={!interactive}
      onClick={interactive ? onToggle : undefined}
      className={cn(
        CELL_BASE,
        CELL_STYLE[state],
        interactive ? "cursor-pointer" : "cursor-default",
      )}
    >
      <CellGlyph state={state} />
    </button>
  );
  if (!reason) return button;
  return <SimpleTooltip tooltip={reason}>{button}</SimpleTooltip>;
}

/** What a row covers, opening the editor that narrows it. */
export function DropdownChip({
  children,
  label,
  onClick,
  tone = "default",
}: {
  children: ReactNode;
  /** Names the control for assistive tech. */
  label: string;
  onClick?: () => void;
  tone?: "default" | "destructive";
}): JSX.Element {
  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={label}
      className={cn(
        "border-border hover:border-foreground/40 inline-flex h-8 max-w-full cursor-pointer items-center gap-1 border px-2 align-middle text-sm",
        tone === "destructive" && "text-destructive border-destructive/40",
      )}
    >
      <span className="truncate">{children}</span>
      <ChevronDown aria-hidden="true" className="size-3.5 shrink-0" />
    </button>
  );
}

/** Marks a row, tool or card the role denies. */
export function DeniedBadge(): JSX.Element {
  return (
    <Badge variant="destructive" size="sm">
      <Badge.LeftIcon>
        <Ban aria-hidden="true" />
      </Badge.LeftIcon>
      <Badge.Text>Denied</Badge.Text>
    </Badge>
  );
}

/**
 * A collapsible section of the role/key editor. Starts folded by default so
 * every section's summary is scannable on page load. Supports controlled or
 * uncontrolled open state.
 */
export function FoldingSection({
  title,
  description,
  summary,
  defaultOpen = false,
  open: controlledOpen,
  onOpenChange,
  sectionId,
  children,
}: {
  title: string;
  description: string;
  /** Short status shown on the right of the heading row, visible even when folded. */
  summary?: ReactNode;
  defaultOpen?: boolean;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  sectionId?: string;
  children: ReactNode;
}): JSX.Element {
  const [uncontrolledOpen, setUncontrolledOpen] = useState(defaultOpen);
  const open = controlledOpen ?? uncontrolledOpen;
  const handleOpenChange = (next: boolean) => {
    setUncontrolledOpen(next);
    onOpenChange?.(next);
  };
  return (
    <Collapsible open={open} onOpenChange={handleOpenChange}>
      <section
        id={sectionId}
        className="border-border flex scroll-mt-24 flex-col gap-3 border-t py-6"
      >
        <CollapsibleTrigger asChild>
          <button
            type="button"
            className="group flex w-full cursor-pointer items-start gap-3 text-left"
          >
            <ChevronRight
              aria-hidden="true"
              className={cn(
                "text-muted-foreground mt-2 size-5 shrink-0 transition-transform",
                open && "rotate-90",
              )}
            />
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
                <h3 className="text-display-xs font-thin">{title}</h3>
                {summary && (
                  <div className="text-muted-foreground ml-auto flex flex-wrap items-center gap-x-3 gap-y-1 text-sm">
                    {summary}
                  </div>
                )}
              </div>
              <p className="text-muted-foreground text-sm">{description}</p>
            </div>
          </button>
        </CollapsibleTrigger>
        <CollapsibleContent className="flex flex-col gap-3 sm:pl-8">
          {children}
        </CollapsibleContent>
      </section>
    </Collapsible>
  );
}

/** A section of the role editor: a ruled heading, a line of help, a count. */
export function EditorSection({
  title,
  description,
  count,
  children,
}: {
  title: string;
  description: string;
  /** A short tally at the far end, e.g. "3 areas granted". */
  count?: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <section className="border-border flex flex-col gap-3 border-t pt-8">
      <div className="flex flex-col gap-1">
        <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
          <h3 className="text-display-xs font-thin">{title}</h3>
          {count && (
            <p className="text-muted-foreground ml-auto text-sm">{count}</p>
          )}
        </div>
        <p className="text-muted-foreground text-sm">{description}</p>
      </div>
      {children}
    </section>
  );
}

/** A row's name, which opens and closes what sits under it. */
export function RowToggle({
  name,
  detail,
  label,
  strong = false,
  open,
  disabled,
  onToggle,
}: {
  name: string;
  detail?: string;
  /** Names the control when the row's name alone would not say what opens. */
  label?: string;
  strong?: boolean;
  open: boolean;
  /** A search shows every match, so projects stay open while it runs. */
  disabled: boolean;
  onToggle: () => void;
}): JSX.Element {
  return (
    <button
      type="button"
      disabled={disabled}
      onClick={disabled ? undefined : onToggle}
      aria-expanded={open}
      aria-label={label}
      className={cn(
        "-ml-1 flex max-w-full items-start gap-1 text-left",
        disabled ? "cursor-default" : "cursor-pointer",
      )}
    >
      <ChevronRight
        aria-hidden="true"
        className={cn(
          "mt-0.5 size-4 shrink-0 transition-transform",
          open && "rotate-90",
        )}
      />
      <span className="min-w-0">
        <span className={cn("block truncate", strong && "font-medium")}>
          {name}
        </span>
        {detail && (
          <span className="text-muted-foreground block text-xs">{detail}</span>
        )}
      </span>
    </button>
  );
}
