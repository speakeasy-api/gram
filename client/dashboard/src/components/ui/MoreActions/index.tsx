import { omitProps } from "@/lib/omit-props";
import { cn } from "@/lib/utils";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/Dropdown";
import { Icon } from "@/components/ui/Icon";
import type { IconName } from "@/components/ui/Icon/names";
import { Fragment, useEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/Button";
import { Spinner } from "@/components/ui/Spinner";

export type Action = {
  icon?: IconName;
  label: string;
  onClick: () => void;
  disabled?: boolean;
  destructive?: boolean;
  /** Secondary line under the label, e.g. why a disabled action is unavailable. */
  description?: string;
  /** Render a separator above this item (context menus and custom dropdown renderers). */
  separatorBefore?: boolean;
};

// Attributes the trigger's menu wiring owns. Radix sets them on the trigger
// (the menu's aria-labelledby points at the trigger id), so a caller value is
// dropped rather than allowed to replace them.
const PROTECTED_TRIGGER_ATTRIBUTES = [
  "id",
  "role",
  "aria-expanded",
  "aria-haspopup",
  "aria-controls",
  "data-state",
] as const;

// Extra attributes (`data-*`, other `aria-*`) reach the trigger <button>, the
// only element MoreActions renders in place (the menu is portalled). Radix
// sets no `aria-labelledby` on the trigger, so a caller's one names it.
type TriggerAttributes = Omit<
  React.ButtonHTMLAttributes<HTMLButtonElement>,
  | "children"
  | "dangerouslySetInnerHTML"
  | "className"
  | "disabled"
  | "style"
  | "type"
  | (typeof PROTECTED_TRIGGER_ATTRIBUTES)[number]
>;

export function MoreActions({
  actions,
  triggerLabel,
  triggerAriaLabel,
  triggerLoading,
  triggerDisabled,
  triggerStyle,
  triggerIcon = "ellipsis-vertical",
  ...extraTriggerAttributes
}: TriggerAttributes & {
  actions: Action[];
  triggerLabel?: string;
  /** Accessible name for an icon-only trigger. */
  triggerAriaLabel?: string;
  /** Shows a spinner in place of the trigger icon, disables it, and restores
   * trigger focus when the async action completes. */
  triggerLoading?: boolean;
  /** Disables the trigger without presenting it as the active async action. */
  triggerDisabled?: boolean;
  /** Inline style for the trigger button. Every `Button` carries a 200ms
   * `transition-all` (`button.tsx`'s `.trans`), which per the CSS
   * Transitions spec holds a `visible → hidden` element at `visible` for
   * the whole transition before flipping — so a trigger inheriting
   * `visibility` from an ancestor that toggles it visually lingers ~200ms
   * after the rest of that ancestor's subtree has already vanished. Pass
   * `{ transitionProperty: "none" }` when this trigger's own visibility is
   * driven by an ancestor's `visible`/`invisible` toggle. */
  triggerStyle?: React.CSSProperties;
  /** The icon-only trigger's glyph. */
  triggerIcon?: IconName;
}): JSX.Element {
  const triggerProps = omitProps(
    extraTriggerAttributes,
    PROTECTED_TRIGGER_ATTRIBUTES,
  );
  const [isOpen, setIsOpen] = useState(false);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const wasTriggerLoading = useRef(false);
  const pendingFocusRestore = useRef(false);

  useEffect(() => {
    if (wasTriggerLoading.current && !triggerLoading) {
      pendingFocusRestore.current = true;
    }
    wasTriggerLoading.current = triggerLoading === true;

    const trigger = triggerRef.current;
    if (
      pendingFocusRestore.current &&
      !triggerLoading &&
      !triggerDisabled &&
      trigger
    ) {
      trigger.focus();
      pendingFocusRestore.current = false;
    }
  }, [triggerDisabled, triggerLoading]);

  const wrapOnClick =
    (onClick: () => void) => (e: React.MouseEvent<HTMLDivElement>) => {
      e.stopPropagation();
      e.preventDefault();
      setIsOpen(false);
      onClick();
    };

  return (
    <DropdownMenu open={isOpen} onOpenChange={setIsOpen}>
      <DropdownMenuTrigger asChild>
        {triggerLabel ? (
          <Button
            {...triggerProps}
            ref={triggerRef}
            variant="tertiary"
            size="sm"
            disabled={triggerLoading || triggerDisabled}
            aria-busy={triggerLoading === true}
            style={triggerStyle}
          >
            {triggerLoading ? (
              <Spinner className="mr-1.5 size-4" />
            ) : (
              <Icon name="ellipsis-vertical" className="mr-1.5 size-4" />
            )}
            {triggerLabel}
          </Button>
        ) : (
          <Button
            {...triggerProps}
            ref={triggerRef}
            variant="tertiary"
            size="sm"
            className="mx-[-4px] h-8 w-8 p-0"
            disabled={triggerLoading || triggerDisabled}
            aria-busy={triggerLoading === true}
            style={triggerStyle}
          >
            {triggerLoading ? (
              <Spinner className="mr-0 size-4" />
            ) : (
              <Icon name={triggerIcon} className="size-4" />
            )}
            <Button.Text className="sr-only">
              {triggerLoading
                ? "Action in progress"
                : (triggerAriaLabel ?? "Open menu")}
            </Button.Text>
          </Button>
        )}
      </DropdownMenuTrigger>
      <DropdownMenuContent
        align="end"
        onCloseAutoFocus={(e) => {
          if (triggerLoading) e.preventDefault();
        }}
      >
        {actions.map((action, index) => (
          <Fragment key={index}>
            {action.separatorBefore && <DropdownMenuSeparator />}
            <DropdownMenuItem
              onClick={wrapOnClick(action.onClick)}
              disabled={action.disabled}
              className={cn(
                "group flex cursor-pointer items-center justify-between",
                action.destructive &&
                  "text-destructive hover:bg-accent focus:text-destructive",
              )}
            >
              <div className="min-w-0">
                <div>{action.label}</div>
                {action.description ? (
                  <div className="text-muted-foreground mt-0.5 text-xs font-normal">
                    {action.description}
                  </div>
                ) : null}
              </div>
              {action.icon && (
                <Icon
                  name={action.icon}
                  className={cn(
                    "size-3 opacity-0 group-hover:opacity-100",
                    action.destructive && "text-destructive",
                  )}
                />
              )}
            </DropdownMenuItem>
          </Fragment>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
