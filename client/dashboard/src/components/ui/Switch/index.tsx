"use client";

import { cn } from "@/lib/utils";

// Extra attributes (`id`, `data-*`, other `aria-*`) reach the <button>; the
// switch's own role, state and click handling cannot be overridden.
export interface SwitchProps extends Omit<
  React.ComponentPropsWithoutRef<"button">,
  | "onClick"
  | "onChange"
  | "type"
  | "role"
  | "aria-checked"
  | "children"
  | "dangerouslySetInnerHTML"
> {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
  "aria-label"?: string;
  "aria-labelledby"?: string;
  className?: string;
}

export function Switch({
  checked,
  onCheckedChange,
  disabled = false,
  className,
  ...props
}: SwitchProps): JSX.Element {
  return (
    <button
      {...props}
      type="button"
      onClick={() => onCheckedChange(!checked)}
      disabled={disabled}
      role="switch"
      aria-checked={checked}
      className={cn(
        "focus-visible:ring-ring relative inline-flex h-5 w-9 shrink-0 items-center rounded-full transition-colors focus-visible:ring-2 focus-visible:ring-offset-2 focus-visible:outline-none disabled:cursor-not-allowed disabled:opacity-50",
        checked ? "bg-primary" : "bg-input",
        className,
      )}
    >
      <span
        className={cn(
          "bg-card pointer-events-none block size-4 rounded-full shadow-sm ring-0 transition-transform",
          checked ? "translate-x-4.5" : "translate-x-0.5",
        )}
      />
    </button>
  );
}
